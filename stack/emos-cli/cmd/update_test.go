package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/automatika-robotics/emos-cli/internal/config"
)

// upstreamManifest is the manifest the repository holds, and localDeps what a
// robot added to its copy.
const (
	upstreamManifest = "[workspace]\nname = \"emos\"\nplatforms = [\"linux-64\", \"linux-aarch64\"]\n\n" +
		"[dependencies]\npython = \">=3.11\"\ncmake = \"*\"\nmake = \"*\"\npip = \"*\"\n\n[tasks]\nsetup = \"true\"\n"
	localDeps = "\n[target.linux-aarch64.dependencies]\nros-jazzy-realsense2-camera = \">=4.56.4,<5\"\n"
)

// pixiWorkspace makes a repository that holds upstreamManifest on main and a
// clone of it, the pixi workspace, to which localDeps are added. A pixi on the
// PATH reports a machine without CUDA and records its other calls in the
// workspace's "pixi-calls". It returns the repository and the workspace.
func pixiWorkspace(t *testing.T) (string, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("pixi support is unix-only")
	}
	rebuild := updateRebuild
	t.Cleanup(func() { updateRebuild = rebuild })
	updateRebuild = true // no lookup of the latest kompass-core
	for _, kv := range []string{"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t"} {
		name, value, _ := strings.Cut(kv, "=")
		t.Setenv(name, value)
	}
	t.Setenv("HOME", t.TempDir())
	bin := t.TempDir()
	pixi := "#!/bin/sh\nif [ \"$1\" = info ]; then echo '{\"version\": \"0.86.0\", \"platform\": \"linux-64\", \"virtual_packages\": []}'; exit 0; fi\n" +
		"echo \"$*\" >> pixi-calls\n"
	if err := os.WriteFile(filepath.Join(bin, "pixi"), []byte(pixi), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	origin, project := filepath.Join(t.TempDir(), "origin"), filepath.Join(t.TempDir(), "emos")
	git(t, "", "init", "-q", "-b", "main", origin)
	os.WriteFile(filepath.Join(origin, "pixi.toml"), []byte(upstreamManifest), 0o644)
	git(t, origin, "add", "pixi.toml")
	git(t, origin, "commit", "-q", "-m", "first")
	git(t, "", "clone", "-q", origin, project)
	os.WriteFile(filepath.Join(project, "pixi.toml"), []byte(upstreamManifest+localDeps), 0o644)
	return origin, project
}

// git runs git in dir and returns what it printed.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestAFailedFetchLeavesThePixiWorkspaceAsItWas(t *testing.T) {
	_, project := pixiWorkspace(t)
	git(t, project, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "unreachable"))
	head := git(t, project, "rev-parse", "HEAD")

	err := updatePixi(&config.EMOSConfig{PixiProjectDir: project})
	if err == nil || !strings.Contains(err.Error(), "could not fetch") {
		t.Fatalf("updatePixi = %v, want the failed fetch", err)
	}
	if got, _ := os.ReadFile(filepath.Join(project, "pixi.toml")); string(got) != upstreamManifest+localDeps {
		t.Errorf("the manifest changed:\n%s", got)
	}
	if stash := git(t, project, "stash", "list"); stash != "" {
		t.Errorf("the manifest was left in a stash: %s", stash)
	}
	if got := git(t, project, "rev-parse", "HEAD"); got != head {
		t.Errorf("the workspace moved to %s", got)
	}
	if _, err := os.Stat(filepath.Join(project, "pixi-calls")); err == nil {
		t.Error("pixi was asked to change the workspace")
	}
}

func TestAnUpdateCarriesLocalPixiDependenciesAcrossThePull(t *testing.T) {
	origin, project := pixiWorkspace(t)
	// The release changes the manifest too, away from what the robot added
	changed := strings.Replace(upstreamManifest, "name = \"emos\"\n", "name = \"emos\"\nversion = \"0.9.0\"\n", 1)
	os.WriteFile(filepath.Join(origin, "pixi.toml"), []byte(changed), 0o644)
	git(t, origin, "commit", "-q", "-am", "release")

	if err := updatePixi(&config.EMOSConfig{PixiProjectDir: project}); err != nil {
		t.Fatalf("updatePixi: %v", err)
	}
	if got, want := git(t, project, "rev-parse", "HEAD"), git(t, origin, "rev-parse", "HEAD"); got != want {
		t.Errorf("the workspace is at %s, the release is %s", got, want)
	}
	if got, _ := os.ReadFile(filepath.Join(project, "pixi.toml")); string(got) != changed+localDeps {
		t.Errorf("want the release's manifest with the robot's dependencies, got:\n%s", got)
	}
	if stash := git(t, project, "stash", "list"); stash != "" {
		t.Errorf("a stash was left behind: %s", stash)
	}
	if calls, _ := os.ReadFile(filepath.Join(project, "pixi-calls")); string(calls) != "install\nrun setup\n" {
		t.Errorf("pixi was called as\n%s", calls)
	}
}
