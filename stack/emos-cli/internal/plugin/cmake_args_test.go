package plugin

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/automatika-robotics/emos-cli/internal/api"
	"github.com/automatika-robotics/emos-cli/internal/config"
)

// pluginWithSource makes a robot plugin whose manifest declares one source
// repository, driver, built with cmakeArgs (a YAML list, or "" for none).
func pluginWithSource(t *testing.T, slug, cmakeArgs string) api.Plugin {
	t.Helper()
	entry := robotEntry(t, slug)
	manifest := "sources:\n  - git: " + gitRepo(t, "driver") + "\n"
	if cmakeArgs != "" {
		manifest += "    cmake_args: " + cmakeArgs + "\n"
	}
	origin := entry.Repo[len("file://"):]
	writeFile(t, filepath.Join(origin, ManifestFile), manifest)
	for _, args := range [][]string{
		{"add", ManifestFile},
		{"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-qm", "manifest"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = origin
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return entry
}

// lastBuild is the command of the most recent colcon build.
func lastBuild(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(os.Getenv("FAKE_BUILDS"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	return lines[len(lines)-1]
}

// metaPaths is the meta file's CMake arguments per package dir, nil if there
// is no meta file.
func metaPaths(t *testing.T) map[string][]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(config.WorkspaceDir, metaFile))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var meta colconMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		t.Fatalf("meta file: %v\n%s", err, data)
	}
	paths := map[string][]string{}
	for dir, pkg := range meta.Paths {
		paths[dir] = pkg.CMakeArgs
	}
	return paths
}

func TestInstallBuildsASourceWithItsCMakeArgs(t *testing.T) {
	useTempInstall(t)
	entry := pluginWithSource(t, "new_robot", "[-DENABLE_TRANSFORM=ON]")
	if err := Install(config.LoadConfig(), entry, io.Discard); err != nil {
		t.Fatalf("Install: %v", err)
	}
	// Only the source is listed: the plugin itself builds as before.
	want := map[string][]string{"src/driver": {cmakeBuildType, "-DENABLE_TRANSFORM=ON"}}
	if got := metaPaths(t); !reflect.DeepEqual(got, want) {
		t.Errorf("meta file = %v, want %v", got, want)
	}
	if got := lastBuild(t); !strings.HasSuffix(got, colconBuild+" --metas "+metaFile) {
		t.Errorf("build command = %q; the meta file was not passed", got)
	}
}

func TestInstallWithoutCMakeArgsBuildsAsBefore(t *testing.T) {
	useTempInstall(t)
	cache := filepath.Join(config.WorkspaceDir, "build", "old_robot", "CMakeCache.txt")
	writeFile(t, cache, "cache")
	if err := Install(config.LoadConfig(), pluginWithSource(t, "new_robot", ""), io.Discard); err != nil {
		t.Fatalf("Install: %v", err)
	}
	if got := metaPaths(t); got != nil {
		t.Errorf("meta file = %v, want none", got)
	}
	if got := lastBuild(t); !strings.HasSuffix(got, colconBuild) {
		t.Errorf("build command = %q, want it to end with %q", got, colconBuild)
	}
	if !exists(cache) {
		t.Error("the build tree was cleared although no CMake arguments changed")
	}
}

func TestReplacingAPluginDropsItsCMakeArgs(t *testing.T) {
	useTempInstall(t)
	if err := Install(config.LoadConfig(), pluginWithSource(t, "with_args", "[-DENABLE_TRANSFORM=ON]"), io.Discard); err != nil {
		t.Fatalf("Install: %v", err)
	}
	// What the first build left behind: the option, cached as on.
	cache := filepath.Join(config.WorkspaceDir, "build", "driver", "CMakeCache.txt")
	writeFile(t, cache, "ENABLE_TRANSFORM:BOOL=ON")

	// The next robot builds the same source without arguments.
	if err := Install(config.LoadConfig(), pluginWithSource(t, "without_args", ""), io.Discard); err != nil {
		t.Fatalf("Install: %v", err)
	}
	if got := metaPaths(t); got != nil {
		t.Errorf("meta file = %v; the replaced plugin's arguments were kept", got)
	}
	if got := lastBuild(t); !strings.HasSuffix(got, colconBuild) {
		t.Errorf("build command = %q, want it to end with %q", got, colconBuild)
	}
	if exists(cache) {
		t.Error("the build tree still holds the option the replaced plugin set")
	}
}

func TestFailedBuildKeepsThePreviousCMakeArgs(t *testing.T) {
	useTempInstall(t)
	if err := Install(config.LoadConfig(), pluginWithSource(t, "with_args", "[-DENABLE_TRANSFORM=ON]"), io.Discard); err != nil {
		t.Fatalf("Install: %v", err)
	}
	cache := filepath.Join(config.WorkspaceDir, "build", "driver", "CMakeCache.txt")
	writeFile(t, cache, "ENABLE_TRANSFORM:BOOL=ON")
	before := metaPaths(t)

	t.Setenv("FAKE_BUILD_FAIL", "1")
	if err := Install(config.LoadConfig(), pluginWithSource(t, "without_args", ""), io.Discard); err == nil {
		t.Fatal("a failed build must fail the install")
	}
	if got := metaPaths(t); !reflect.DeepEqual(got, before) {
		t.Errorf("meta file = %v, want %v as before the failed install", got, before)
	}
	if !exists(cache) {
		t.Error("the build tree of the working setup was not put back")
	}
}

func TestSourceCMakeArgsMergesPluginsSharingASource(t *testing.T) {
	src := useTempWorkspace(t)
	writeFile(t, filepath.Join(src, "robot", ManifestFile),
		"sources:\n  - git: https://example.com/driver\n    cmake_args: [-DA=1, -DB=2]\n  - git: https://example.com/msgs\n")
	writeFile(t, filepath.Join(src, "sensor", ManifestFile),
		"sources:\n  - git: https://example.com/driver.git\n    cmake_args: [-DB=2, -DC=3]\n")
	mkdirs(t, src, "driver", "msgs")

	got, err := sourceCMakeArgs()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{"driver": {"-DA=1", "-DB=2", "-DC=3"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("sourceCMakeArgs = %v, want %v", got, want)
	}
}

func TestPackageDirs(t *testing.T) {
	src := useTempWorkspace(t)
	// A source that is one package, with CMake projects of its own inside.
	writeFile(t, filepath.Join(src, "single", "package.xml"), "")
	writeFile(t, filepath.Join(src, "single", "src", "vendored", "CMakeLists.txt"), "")
	// A source that only holds packages.
	writeFile(t, filepath.Join(src, "multi", "a", "package.xml"), "")
	writeFile(t, filepath.Join(src, "multi", "group", "b", "CMakeLists.txt"), "")
	writeFile(t, filepath.Join(src, "multi", ".git", "hooks", "CMakeLists.txt"), "")
	mkdirs(t, src, "docs_only")

	cases := map[string][]string{
		"single":    {"src/single"},
		"multi":     {"src/multi/a", "src/multi/group/b"},
		"docs_only": nil,
	}
	for source, want := range cases {
		got, err := packageDirs(source)
		if err != nil {
			t.Fatalf("%s: %v", source, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("packageDirs(%s) = %v, want %v", source, got, want)
		}
	}
}

func TestBuildMetaRejectsCMakeArgsForASourceWithoutPackages(t *testing.T) {
	src := useTempWorkspace(t)
	writeFile(t, filepath.Join(src, "robot", ManifestFile),
		"sources:\n  - git: https://example.com/docs_only\n    cmake_args: [-DA=1]\n")
	mkdirs(t, src, "docs_only")
	if _, err := buildMeta(); err == nil {
		t.Fatal("arguments that would reach no package must fail the build")
	}
}
