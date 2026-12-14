package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/automatika-robotics/emos-cli/internal/api"
	"github.com/automatika-robotics/emos-cli/internal/config"
	"github.com/automatika-robotics/emos-cli/internal/container"
	"github.com/automatika-robotics/emos-cli/internal/installer"
	"github.com/automatika-robotics/emos-cli/internal/plugin"
	"github.com/automatika-robotics/emos-cli/internal/ui"
	"github.com/automatika-robotics/emos-cli/internal/updcheck"
	"github.com/spf13/cobra"
)

// printUpdateAvailable consults the cached latest-release tag and, if it
// names a strictly newer version than this binary, prints a one-line
// nudge. Silent on dev builds, or when no value is cached yet or on parse
// failures. Called by `emos status` and `emos version`.
func printUpdateAvailable() {
	latest, ok := updcheck.RefreshIfStale(updcheck.DefaultRefreshInterval)
	if !ok || !updcheck.IsNewer(config.Version, latest) {
		return
	}
	ui.Faint(fmt.Sprintf("→ Update available: v%s (current v%s) -- run 'emos update'",
		latest, config.Version))
}

var updateCmd = &cobra.Command{
	Use:   "update",
	Short: "Update EMOS to the latest version",
	RunE:  runUpdate,
}

// updateRebuild makes an update build what it would otherwise skip as current.
var updateRebuild bool

func init() {
	updateCmd.Flags().BoolVar(&updateRebuild, "rebuild", false,
		"Rebuild what an update keeps when it is still good (kompass-core, CUDA dependency builds)")
}

func runUpdate(cmd *cobra.Command, args []string) error {
	banner()

	// Self-update the CLI binary first
	updated, err := selfUpdateCLI()
	if err != nil {
		ui.Warn("CLI self-update failed: " + err.Error())
		ui.Info("Continuing with current version...")
		fmt.Println()
	}
	if updated {
		restartDashboard()
		fmt.Println()
		ui.Info("Please run 'emos update' again to update your installation.")
		return nil
	}

	cfg := config.LoadConfig()
	if !cfg.IsInstalled() {
		ui.Error("No existing installation found.")
		fmt.Println("  Please run 'emos install' first.")
		return fmt.Errorf("no installation config")
	}

	ui.Info("Current mode: " + string(cfg.Mode))
	fmt.Println()

	var modeErr error
	switch cfg.Mode {
	case config.ModeOSSContainer:
		modeErr = updateOSSContainer(cfg)
	case config.ModeNative:
		modeErr = updateNative(cfg)
	case config.ModePixi:
		modeErr = updatePixi(cfg)
	default:
		return fmt.Errorf("unknown mode: %s", cfg.Mode)
	}
	if modeErr != nil {
		return modeErr
	}

	// Pull the installed plugins, robot and sensors, to their latest commits
	// and rebuild them.
	if len(cfg.Plugins()) > 0 {
		fmt.Println()
		ui.Header("UPDATING PLUGINS")
		// The stack is already updated, so a busy plugin lock skips this step
		// rather than failing the whole update.
		if unlock, err := lockPlugins(); err == nil {
			defer unlock()
			if err := plugin.Update(cfg, os.Stdout); err != nil {
				ui.Warn("Plugin update failed: " + err.Error())
			} else {
				fmt.Println()
				ui.SuccessBox("EMOS plugins are up to date!")
			}
		}
	}
	refreshLicense()
	return nil
}

// refreshLicense verifies the kept licence again when the portal can be
// reached. An update never fails on it, and an unreachable portal goes unsaid.
func refreshLicense() {
	old := config.LoadLicense()
	if old == nil {
		return
	}
	lic, err := api.VerifyLicense(old.Key)
	switch {
	case err == nil:
		if config.SaveLicense(lic) == nil && lic.PluginSlug != old.PluginSlug {
			ui.Warn("The license on this machine is now for " + licensedRobot(lic) + ", it was for " + licensedRobot(old) + ".")
			ui.Faint("Install its plugin with 'emos plugin install " + lic.PluginSlug + "'.")
		}
	case errors.Is(err, api.ErrInvalidLicense), errors.Is(err, api.ErrLicenseNotClaimed):
		ui.Warn("The portal no longer accepts the license kept on this machine. Ask about it at " + config.SupportURL + ".")
	}
}

// restartDashboard restarts the dashboard service, when it runs, so it serves
// the binary the self-update just installed.
func restartDashboard() {
	if !installer.IsActive(config.DashboardServiceName) {
		return
	}
	ui.Info("Restarting the dashboard on the new version (requires sudo)...")
	// The unit follows the binary: this version's definition replaces the one
	// on disk before the restart
	if bin, err := dashboardBinary(); err == nil {
		user := installer.UnitUser(config.DashboardServiceName)
		if err := installer.DashboardUnit(bin, user, config.DashboardPort()).Refresh(); err != nil {
			ui.Warn("The dashboard unit was not updated: " + err.Error())
		}
	}
	if err := installer.RestartUnit(config.DashboardServiceName); err != nil {
		ui.Warn("The dashboard still runs the previous version: " + err.Error())
		ui.Faint("Restart it with 'sudo systemctl restart " + config.DashboardServiceName + "'.")
	}
}

// selfUpdateCLI checks for a newer CLI release and replaces the current binary.
// Returns true if the binary was updated and the caller should exit.
func selfUpdateCLI() (bool, error) {
	if strings.HasPrefix(config.Version, "dev") {
		ui.Info("Development build, skipping CLI update check.")
		return false, nil
	}

	ui.Info("Checking for CLI updates...")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	latestVersion, err := updcheck.Latest(ctx)
	if err != nil {
		return false, fmt.Errorf("failed to check releases: %w", err)
	}
	if !updcheck.IsNewer(config.Version, latestVersion) {
		ui.Success("CLI is already up to date (v" + config.Version + ")")
		return false, nil
	}

	// The asset list names the per-arch binary
	resp, err := http.Get(config.ReleaseTagURL(latestVersion))
	if err != nil {
		return false, fmt.Errorf("failed to fetch release assets: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return false, fmt.Errorf("GitHub API returned %d", resp.StatusCode)
	}

	var release struct {
		TagName string `json:"tag_name"`
		Assets  []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		return false, fmt.Errorf("failed to parse release: %w", err)
	}

	// Find the binary for current architecture
	arch := runtime.GOARCH
	binaryName := fmt.Sprintf("emos-linux-%s", arch)
	var downloadURL string
	for _, a := range release.Assets {
		if a.Name == binaryName {
			downloadURL = a.BrowserDownloadURL
			break
		}
	}
	if downloadURL == "" {
		return false, fmt.Errorf("no binary found for linux-%s in release %s", arch, release.TagName)
	}

	ui.Info(fmt.Sprintf("Updating CLI: v%s -> v%s", config.Version, latestVersion))

	// Download to temp file
	tmpFile, err := os.CreateTemp("", "emos-update-*")
	if err != nil {
		return false, fmt.Errorf("failed to create temp file: %w", err)
	}
	defer os.Remove(tmpFile.Name())

	dlResp, err := http.Get(downloadURL)
	if err != nil {
		tmpFile.Close()
		return false, fmt.Errorf("failed to download: %w", err)
	}
	defer dlResp.Body.Close()

	if _, err := io.Copy(tmpFile, dlResp.Body); err != nil {
		tmpFile.Close()
		return false, fmt.Errorf("failed to write binary: %w", err)
	}
	tmpFile.Close()

	if err := os.Chmod(tmpFile.Name(), 0755); err != nil {
		return false, fmt.Errorf("failed to chmod: %w", err)
	}

	// Find where the current binary lives
	selfPath, err := os.Executable()
	if err != nil {
		return false, fmt.Errorf("cannot determine binary path: %w", err)
	}

	// Replace binary (may need sudo)
	if err := os.Rename(tmpFile.Name(), selfPath); err != nil {
		// Rename failed (cross-device or permissions), root writes the new one
		// beside it and moves it over.
		replace := exec.Command("sudo", "sh", "-c",
			`install -m 0755 "$1" "$2.new" && mv -f "$2.new" "$2" || { rm -f "$2.new"; exit 1; }`,
			"sh", tmpFile.Name(), selfPath)
		replace.Stderr = os.Stderr
		if err := replace.Run(); err != nil {
			return false, fmt.Errorf("failed to replace binary (try running with sudo): %w", err)
		}
	}

	ui.Success("CLI updated to v" + latestVersion)
	return true, nil
}

func updateOSSContainer(cfg *config.EMOSConfig) error {
	// The channel's image; plugin builds read it from the config
	image := config.PublicImageTag(cfg.ROSDistro)
	if cfg.ImageTag != image {
		cfg.ImageTag = image
		if err := config.SaveConfig(cfg); err != nil {
			ui.Warn("Failed to save config: " + err.Error())
		}
	}

	fmt.Println("  Checking for EMOS container updates...")
	fmt.Println()

	// Pull latest image
	ui.Info("Pulling latest image: " + image)
	if err := container.Pull(image); err != nil {
		return fmt.Errorf("failed to pull image: %w", err)
	}
	ui.Success("Pulled latest image.")

	// Recreate container
	if container.Exists(config.ContainerName) {
		if err := ui.Spinner("Removing existing container...", func() error {
			return container.Remove(config.ContainerName)
		}); err != nil {
			return fmt.Errorf("failed to remove container: %w", err)
		}
	}

	if err := ui.Spinner("Starting updated EMOS container...", func() error {
		return container.Run(config.ContainerName, image)
	}); err != nil {
		return fmt.Errorf("failed to start container: %w", err)
	}

	fmt.Println()
	ui.SuccessBox("EMOS container updated successfully!")
	return nil
}

func updatePixi(cfg *config.EMOSConfig) error {
	projectDir := cfg.PixiProjectDir
	if projectDir == "" {
		ui.Error("No pixi project directory configured.")
		return fmt.Errorf("pixi project dir not set")
	}

	if _, err := installer.ResolvePixi(); err != nil {
		ui.Error("pixi is required to update a pixi-mode install but was not found.")
		fmt.Println("  Install it with: " + installer.PixiInstallHint)
		return err
	}

	fmt.Println("  Updating EMOS pixi workspace...")
	fmt.Println()

	// Fetched before anything is changed, so a link that drops leaves the
	// workspace as it was. A nightly's tag or main, whichever this binary follows.
	ref := config.WorkspaceRef()
	if err := ui.Spinner("Fetching "+ref+"...", func() error {
		return runGit(projectDir, "fetch", "--depth", "1", "origin", ref)
	}); err != nil {
		return fmt.Errorf("could not fetch %s: %w", ref, err)
	}

	// The CUDA wheels leave the manifest for the pull. They are kept and put
	// back at the end, unless a rebuild is asked for.
	hasCUDA := installer.HasCUDAPackages(projectDir)
	keepCUDA := !updateRebuild && (hasCUDA || installer.KeptCUDAWheels(projectDir))
	if hasCUDA {
		ui.Info("Putting the CUDA packages aside for the update...")
	}
	setAside := installer.RemoveCUDAPackages
	if keepCUDA {
		setAside = installer.SetAsideCUDAPackages
	}
	if err := setAside(projectDir, pixiBuildEnv()); err != nil {
		return err
	}
	// Same for the machine's CUDA platform version
	if err := installer.ClearMachineCUDA(projectDir); err != nil {
		return err
	}

	// Preserve user-added pixi dependencies across the git pull: stash the
	// manifest, pull, then reapply.
	stashed := gitTreeDirty(projectDir, "pixi.toml")
	if stashed {
		if err := runGit(projectDir, "stash", "push", "-m",
			"emos-update: preserve local pixi deps", "--", "pixi.toml"); err != nil {
			return fmt.Errorf("could not preserve local pixi dependencies: %w", err)
		}
		ui.Info("Preserved local pixi dependencies for the update.")
	}

	// Only local git work while the manifest is stashed
	checkoutErr := runGit(projectDir, "checkout", "--detach", "FETCH_HEAD")

	// Reapply the preserved dependencies.
	if stashed {
		if err := runGit(projectDir, "stash", "pop"); err != nil {
			ui.Error("Your local pixi dependencies could not be reapplied -- this release changed pixi.toml.")
			fmt.Println("  Resolve the conflict in " + projectDir + "/pixi.toml" +
				" (your changes are saved via `git stash`), then run 'emos update' again.")
			return fmt.Errorf("pixi manifest conflict during update")
		}
		ui.Success("Reapplied local pixi dependencies.")
	}
	if checkoutErr != nil {
		return fmt.Errorf("could not check out %s: %w", ref, checkoutErr)
	}

	// Update submodules
	if err := ui.Spinner("Updating submodules...", func() error {
		return runGit(projectDir, "submodule", "update", "--init", "--depth", "1")
	}); err != nil {
		return fmt.Errorf("submodule update failed: %w", err)
	}

	// Reinstall dependencies
	ui.Info("Updating pixi environment...")
	if err := setMachineCUDA(projectDir); err != nil {
		return err
	}
	if err := installer.RunPixi(projectDir, pixiBuildEnv(), "install"); err != nil {
		return err
	}

	// Rebuild. Environment is settled by now, so a kompass-core that still
	// loads and is the latest stays as it is.
	env := pixiBuildEnv()
	if !updateRebuild {
		current, note := installer.KompassCoreCurrent(func(script string) (string, error) {
			return installer.PixiOutput(projectDir, script)
		})
		ui.Info(note)
		if current {
			env = append(env, "EMOS_SKIP_KOMPASS_CORE=1")
		}
	}
	ui.Info("Rebuilding EMOS packages...")
	if err := installer.CleanStackBuild(projectDir); err != nil {
		return err
	}
	if err := installer.RunPixi(projectDir, env, "run", "setup"); err != nil {
		return err
	}

	fmt.Println()
	ui.SuccessBox("EMOS pixi workspace updated successfully!")
	if keepCUDA {
		packages := strings.Join(installer.CUDAPackages, " and ")
		err := installer.RestoreCUDAPackages(projectDir, pixiBuildEnv())
		if err == nil {
			ui.Success(packages + " keep their CUDA builds.")
			return nil
		}
		ui.Info("The CUDA builds of " + packages + " cannot be kept: " + err.Error())
		if err := installer.RemoveCUDAPackages(projectDir, pixiBuildEnv()); err != nil {
			return err
		}
	}
	offerCUDAPackages(projectDir)
	return nil
}

// gitTreeDirty reports whether any of the given paths have uncommitted changes
// in the repository at dir.
func gitTreeDirty(dir string, paths ...string) bool {
	args := append([]string{"status", "--porcelain", "--"}, paths...)
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	return len(strings.TrimSpace(string(out))) > 0
}

// runGit runs a git command in dir, folding stderr into the returned error.
func runGit(dir string, args ...string) error {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(string(out)))
	}
	return nil
}

func updateNative(cfg *config.EMOSConfig) error {
	wsPath := cfg.WorkspacePath
	if wsPath == "" {
		ui.Error("No workspace path configured.")
		return fmt.Errorf("workspace path not set")
	}

	fmt.Println("  Updating EMOS native workspace...")
	fmt.Println()

	if err := installer.UpdateNative(wsPath, cfg.ROSDistro, updateRebuild); err != nil {
		return err
	}

	fmt.Println()
	ui.SuccessBox("EMOS packages updated successfully!")
	return nil
}
