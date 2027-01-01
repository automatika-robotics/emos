package runner

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/automatika-robotics/emos-cli/internal/config"
	"github.com/automatika-robotics/emos-cli/internal/container"
)

// RunUISecurity runs Sugarcoat's ui_security tool with args in the environment
// recipes run in, so it acts on the keys their UIs use. Output goes to out.
func RunUISecurity(cfg *config.EMOSConfig, out io.Writer, args ...string) error {
	return runSugarcoatTool(cfg, "ui_security", out, os.Stderr, args)
}

// RunRecordings runs Sugarcoat's recordings tool with args in the environment
// recipes run in, as the user their recordings belong to. Output goes to out,
// and what the tool refuses to failed.
func RunRecordings(cfg *config.EMOSConfig, out, failed io.Writer, args ...string) error {
	return runSugarcoatTool(cfg, "recordings", out, failed, args)
}

// runSugarcoatTool runs one of Sugarcoat's tools with args in the environment
// recipes run in.
func runSugarcoatTool(cfg *config.EMOSConfig, tool string, out, failed io.Writer, args []string) error {
	s, err := newStrategy(cfg, "")
	if err != nil {
		return err
	}
	// Runs in the recipes' container, which a run would have started.
	if c, ok := s.(*ContainerStrategy); ok {
		if err := c.ensureRunning(); err != nil {
			return err
		}
	}
	cmd := s.Command(sugarcoatToolShell(tool, args))
	cmd.Stdin = os.Stdin
	cmd.Stdout = out
	cmd.Stderr = failed
	err = cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		// The tool has said what went wrong.
		return fmt.Errorf("%s exited with status %d", tool, exit.ExitCode())
	}
	return err
}

// ErrNoCheck says a plugin has no health check module.
var ErrNoCheck = errors.New("the plugin has no health check")

// noCheckStatus is the exit status of the probe when the module is missing.
const noCheckStatus = 69

// RunPluginCheck runs a plugin's health check, the Python module module, with
// args in the environment recipes run in, attached to this terminal.
func RunPluginCheck(cfg *config.EMOSConfig, module string, args []string) error {
	s, err := newStrategy(cfg, "")
	if err != nil {
		return err
	}
	if c, ok := s.(*ContainerStrategy); ok {
		if err := c.ensureRunning(); err != nil {
			return err
		}
	}
	cmd := s.Command(pluginCheckShell(module, args))
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err = cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if exit.ExitCode() == noCheckStatus {
			return ErrNoCheck
		}
		// The check has said what failed.
		return fmt.Errorf("plugin check exited with status %d", exit.ExitCode())
	}
	return err
}

func pluginCheckShell(module string, args []string) string {
	probe := fmt.Sprintf("python3 -c %s %s",
		shellQuote(fmt.Sprintf("import importlib.util, sys\n"+
			"try:\n    found = importlib.util.find_spec(sys.argv[1])\n"+
			"except ImportError:\n    found = None\n"+
			"sys.exit(0 if found else %d)", noCheckStatus)),
		shellQuote(module))
	run := []string{"exec python3 -m " + shellQuote(module)}
	for _, a := range args {
		run = append(run, shellQuote(a))
	}
	return probe + " && " + strings.Join(run, " ")
}

// StartTool starts shell in the environment recipes run in, without the setup a
// run does, writing its output to out.
func StartTool(cfg *config.EMOSConfig, shell string, out io.Writer) (*RunHandle, error) {
	s, err := newStrategy(cfg, "")
	if err != nil {
		return nil, err
	}
	cmd := s.Command(shell)
	cmd.Stdout = out
	cmd.Stderr = out
	return StartProcess(cmd)
}

func sugarcoatToolShell(tool string, args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = shellQuote(a)
	}
	return strings.Join(append([]string{"ros2 run automatika_ros_sugar " + tool}, quoted...), " ")
}

// ensureRunning starts the container if it is stopped, without the restart a
// run does.
func (s *ContainerStrategy) ensureRunning() error {
	if !container.Exists(config.ContainerName) {
		return fmt.Errorf("container '%s' does not exist — run 'emos install' first", config.ContainerName)
	}
	if container.IsRunning(config.ContainerName) {
		return nil
	}
	return container.Start(config.ContainerName)
}
