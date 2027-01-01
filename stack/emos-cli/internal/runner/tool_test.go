package runner

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/automatika-robotics/emos-cli/internal/config"
)

func TestUISecurityRunsInTheRecipesEnvironment(t *testing.T) {
	withTempDirs(t)
	bin := t.TempDir()
	// pixi run --manifest-path <toml> bash -c <shell>: just runs the shell.
	os.WriteFile(filepath.Join(bin, "pixi"), []byte("#!/bin/sh\nshift 3\nexec \"$@\"\n"), 0o755)
	// ros2 run <pkg> <exe> <args...>: shows what it was asked to run, and where.
	os.WriteFile(filepath.Join(bin, "ros2"), []byte("#!/bin/sh\necho \"$@\"\necho \"data dir: $SUGARCOAT_UI_DATA_DIR\"\n"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	project := t.TempDir()
	os.MkdirAll(filepath.Join(project, "install"), 0o755)
	os.WriteFile(filepath.Join(project, "pixi.toml"), nil, 0o644)
	os.WriteFile(filepath.Join(project, "install", "setup.sh"), nil, 0o644)
	cfg := &config.EMOSConfig{Mode: config.ModePixi, PixiProjectDir: project}

	var out bytes.Buffer
	if err := RunUISecurity(cfg, &out, "keys", "create", "--name", "mission control", "--scopes", "read,command"); err != nil {
		t.Fatal(err)
	}
	if want := "run automatika_ros_sugar ui_security keys create --name mission control --scopes read,command\n"; !strings.Contains(out.String(), want) {
		t.Errorf("ros2 was asked for %q, want %q", out.String(), want)
	}
	if want := "data dir: " + config.UISecurityDir; !strings.Contains(out.String(), want) {
		t.Errorf("output %q lacks %q; the tool must act on the recipes' state directory", out.String(), want)
	}
}

func TestRecordingsRunsSugarcoatsToolInTheRecipesEnvironment(t *testing.T) {
	withTempDirs(t)
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "pixi"), []byte("#!/bin/sh\nshift 3\nexec \"$@\"\n"), 0o755)
	// ros2 run <pkg> <exe> <args...>: shows what it was asked to run, and refuses.
	os.WriteFile(filepath.Join(bin, "ros2"), []byte("#!/bin/sh\necho \"$@\"\necho \"being recorded\" >&2\nexit 1\n"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	project := t.TempDir()
	os.MkdirAll(filepath.Join(project, "install"), 0o755)
	os.WriteFile(filepath.Join(project, "pixi.toml"), nil, 0o644)
	os.WriteFile(filepath.Join(project, "install", "setup.sh"), nil, 0o644)
	cfg := &config.EMOSConfig{Mode: config.ModePixi, PixiProjectDir: project}

	var out, failed bytes.Buffer
	err := RunRecordings(cfg, &out, &failed, "rm", "pick and place_20261230_181508", "2")
	if want := "run automatika_ros_sugar recordings rm pick and place_20261230_181508 2\n"; !strings.Contains(out.String(), want) {
		t.Errorf("ros2 was asked for %q, want %q", out.String(), want)
	}
	if err == nil || !strings.Contains(err.Error(), "recordings exited with status 1") {
		t.Errorf("err = %v, want the tool's exit status", err)
	}
	if failed.String() != "being recorded\n" {
		t.Errorf("the tool's refusal is %q, want what it wrote to its errors", failed.String())
	}
}

func TestUISecurityReportsTheToolsFailureQuietly(t *testing.T) {
	withTempDirs(t)
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "pixi"), []byte("#!/bin/sh\nshift 3\nexec \"$@\"\n"), 0o755)
	os.WriteFile(filepath.Join(bin, "ros2"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	project := t.TempDir()
	os.MkdirAll(filepath.Join(project, "install"), 0o755)
	os.WriteFile(filepath.Join(project, "pixi.toml"), nil, 0o644)
	os.WriteFile(filepath.Join(project, "install", "setup.sh"), nil, 0o644)
	cfg := &config.EMOSConfig{Mode: config.ModePixi, PixiProjectDir: project}

	err := RunUISecurity(cfg, &bytes.Buffer{}, "keys", "list")
	if err == nil || !strings.Contains(err.Error(), "status 1") {
		t.Errorf("err = %v, want the tool's exit status", err)
	}
}

func TestStartToolRunsInTheRecipesEnvironmentWithoutARunsSetup(t *testing.T) {
	withTempDirs(t)
	bin := t.TempDir()
	// pixi run --manifest-path <toml> bash -c <shell>: just runs the shell.
	os.WriteFile(filepath.Join(bin, "pixi"), []byte("#!/bin/sh\nshift 3\nexec \"$@\"\n"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	project := t.TempDir()
	os.MkdirAll(filepath.Join(project, "install"), 0o755)
	os.WriteFile(filepath.Join(project, "pixi.toml"), nil, 0o644)
	os.WriteFile(filepath.Join(project, "install", "setup.sh"), []byte("export FROM_WORKSPACE=yes\n"), 0o644)
	cfg := &config.EMOSConfig{Mode: config.ModePixi, PixiProjectDir: project}

	var out bytes.Buffer
	h, err := StartTool(cfg, "echo workspace sourced: $FROM_WORKSPACE; exit 3", &out)
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := h.Wait(); code != 3 || strings.TrimSpace(out.String()) != "workspace sourced: yes" {
		t.Errorf("exit %d, output %q", code, out.String())
	}

	if _, err := StartTool(&config.EMOSConfig{}, "true", &out); err == nil {
		t.Error("an EMOS that is not installed has no environment to start a tool in")
	}
}

func TestPluginCheckShellRunsTheModuleWithItsArguments(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is needed")
	}
	root := t.TempDir()
	pkg := filepath.Join(root, "robot_pkg")
	os.MkdirAll(pkg, 0o755)
	os.WriteFile(filepath.Join(pkg, "__init__.py"), nil, 0o644)
	os.WriteFile(filepath.Join(pkg, "check.py"),
		[]byte("import sys; print(sys.argv[1:]); sys.exit(1)\n"), 0o644)

	run := func(module string, args ...string) (string, int) {
		cmd := exec.Command("bash", "-c", pluginCheckShell(module, args))
		cmd.Env = append(os.Environ(), "PYTHONPATH="+root)
		out, _ := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), cmd.ProcessState.ExitCode()
	}

	out, code := run("robot_pkg.check", "--only", "a b")
	if out != "['--only', 'a b']" || code != 1 {
		t.Errorf("check printed %q and exited %d, want its arguments and its own status 1", out, code)
	}
	for _, missing := range []string{"robot_pkg.nothing", "no_such_pkg.check"} {
		if out, code := run(missing); code != noCheckStatus {
			t.Errorf("%s: exited %d (%q), want %d", missing, code, out, noCheckStatus)
		}
	}
}

func TestPluginCheckRunsInTheRecipesEnvironment(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is needed")
	}
	withTempDirs(t)
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "pixi"), []byte("#!/bin/sh\nshift 3\nexec \"$@\"\n"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	packages := t.TempDir()
	for name, body := range map[string]string{"passes": "pass", "fails": "raise SystemExit(1)"} {
		pkg := filepath.Join(packages, name)
		os.MkdirAll(pkg, 0o755)
		os.WriteFile(filepath.Join(pkg, "__init__.py"), nil, 0o644)
		os.WriteFile(filepath.Join(pkg, "check.py"), []byte(body+"\n"), 0o644)
	}
	project := t.TempDir()
	os.MkdirAll(filepath.Join(project, "install"), 0o755)
	os.WriteFile(filepath.Join(project, "pixi.toml"), nil, 0o644)
	// The overlay is what puts the plugin's package on the path
	os.WriteFile(filepath.Join(project, "install", "setup.sh"),
		[]byte("export PYTHONPATH="+packages+"\n"), 0o644)
	cfg := &config.EMOSConfig{Mode: config.ModePixi, PixiProjectDir: project}

	if err := RunPluginCheck(cfg, "passes.check", nil); err != nil {
		t.Errorf("a passing check returned %v", err)
	}
	if err := RunPluginCheck(cfg, "fails.check", nil); err == nil || !strings.Contains(err.Error(), "status 1") {
		t.Errorf("a failing check returned %v, want its exit status", err)
	}
	if err := RunPluginCheck(cfg, "nocheck.check", nil); !errors.Is(err, ErrNoCheck) {
		t.Errorf("a plugin without a check returned %v, want ErrNoCheck", err)
	}
}
