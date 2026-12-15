package mapping

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// How long to wait for a map to appear after asking the provider to stop, and
// how often to look. Finishing a map is post-processing, not instant.
var (
	stopTimeout = 90 * time.Second
	stopPoll    = 2 * time.Second
)

// Verb names one of the commands a vendor declares.
type Verb string

const (
	VerbStart      Verb = "start"
	VerbStop       Verb = "stop"
	VerbApply      Verb = "apply"
	VerbAfterApply Verb = "after_apply"
	VerbExport     Verb = "export"
	VerbImport     Verb = "import"
	VerbRemove     Verb = "remove"
)

// Values are what a vendor command is run with.
type Values struct {
	// Name is the map's name. Asked for with start, otherwise the map the
	// command acts on.
	Name string
	// Path is that map's directory in the store, or the archive for import.
	Path string
	// Env is where a new map is made, one of the declared environments or "".
	Env string
	// Dest is the directory an export writes its archive to.
	Dest string
}

// Runner runs one of the declaration's vendor commands. It is given the verb
// and its values rather than an argv, so one that cannot run the command
// itself can pass on which command is meant.
type Runner func(verb Verb, v Values) error

// Command is the argv a declared command renders to with v.
func (d *Declaration) Command(verb Verb, v Values) ([]string, error) {
	vendor := d.Vendor
	if vendor == nil {
		return nil, fmt.Errorf("this robot does not map with its own software")
	}
	var argv []string
	switch verb {
	case VerbStart:
		extra, err := vendor.environmentArgs(v.Env)
		if err != nil {
			return nil, err
		}
		argv = append(render(vendor.Start, vars{"name": v.Name}), extra...)
	case VerbStop:
		argv = render(vendor.Stop, vars{"name": v.Name})
	case VerbApply:
		argv = render(vendor.Apply, vars{"name": v.Name, "path": v.Path})
	case VerbAfterApply:
		argv = render(vendor.AfterApply, vars{"name": v.Name, "path": v.Path})
	case VerbExport:
		argv = render(vendor.Export, vars{"name": v.Name, "path": v.Path, "dest": v.Dest})
	case VerbImport:
		argv = render(vendor.Import, vars{"path": v.Path})
	case VerbRemove:
		argv = render(vendor.Remove, vars{"name": v.Name, "path": v.Path})
		if len(argv) == 0 && vendor.RequiresRoot {
			// No vendor delete command, and the store is owned by the robot's
			// own software, so the command escalates on its own.
			argv = []string{"sudo", "rm", "-rf", "--", v.Path}
		}
	}
	if len(argv) == 0 {
		return nil, fmt.Errorf("this robot's plugin declares no %s command", verb)
	}
	return argv, nil
}

// environmentArgs are the arguments start takes for env. Empty env adds none.
func (v *Vendor) environmentArgs(env string) ([]string, error) {
	if env == "" {
		return nil, nil
	}
	args, declared := v.Environments[env]
	if !declared {
		return nil, fmt.Errorf("this robot's mapping has no %q setting", env)
	}
	return args, nil
}

// EnvironmentChoices are the places a new map can be made in on this robot, in
// the order of Environments. Empty when its mapping has no such setting.
func (d *Declaration) EnvironmentChoices() []string {
	if d.Kind == KindNative {
		return Environments
	}
	var choices []string
	for _, env := range Environments {
		if _, declared := d.Vendor.Environments[env]; declared {
			choices = append(choices, env)
		}
	}
	return choices
}

// direct is the Runner that renders each command and hands it to exec.
func (d *Declaration) direct(exec func(argv []string) error) Runner {
	return func(verb Verb, v Values) error {
		argv, err := d.Command(verb, v)
		if err != nil {
			return err
		}
		return exec(argv)
	}
}

// SystemRunner runs the declaration's commands on this machine with stdio
// inherited, so a sudo password prompt reaches the terminal and the vendor
// tool's output stays visible.
func SystemRunner(d *Declaration) Runner {
	return d.direct(func(argv []string) error {
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		return cmd.Run()
	})
}

// Escalates reports whether a declared argv will ask for a password, so a
// caller can warn before the prompt appears.
func Escalates(argv []string) bool {
	return len(argv) > 0 && argv[0] == "sudo"
}

// VendorSession is a mapping run in progress on the robot's own software.
type VendorSession struct {
	decl   *Declaration
	run    Runner
	name   string
	before map[string]bool
	// StopErr is how the last stop command failed, whether or not a map appeared.
	StopErr error
}

// StartVendor begins a mapping session run by the robot's own software.
//
// name is passed to the provider as given; it may append its own timestamp, so
// the map that appears is not necessarily called this. env is one of
// EnvironmentChoices, or "" for the provider's own default.
func (d *Declaration) StartVendor(name, env string, run Runner) (*VendorSession, error) {
	if d.Kind != KindVendor {
		return nil, fmt.Errorf("this robot does not map with its own software")
	}
	if err := d.CanStart(); err != nil {
		return nil, err
	}
	if err := CheckName(name); err != nil {
		return nil, err
	}
	if _, err := d.Vendor.environmentArgs(env); err != nil {
		return nil, err
	}

	before, err := d.snapshot()
	if err != nil {
		return nil, err
	}
	if err := run(VerbStart, Values{Name: name, Env: env}); err != nil {
		return nil, fmt.Errorf("start mapping: %w", err)
	}
	return &VendorSession{decl: d, run: run, name: name, before: before}, nil
}

// Stop ends the session and returns the map that appeared.
//
// A clean exit code from the provider does not mean a map was written, so what
// Stop waits on is the store, not the return code. Re-issuing stop is opt-in
// via the declaration's stop_retries. Cancelling ctx gives up with
// ErrStopInterrupted.
func (s *VendorSession) Stop(ctx context.Context) (*Map, error) {
	d := s.decl
	var lastErr error
	for attempt := 0; attempt <= d.Vendor.StopRetries; attempt++ {
		if s.StopErr = s.run(VerbStop, Values{Name: s.name}); s.StopErr != nil {
			lastErr = s.StopErr
		}
		m, err := s.await(ctx, stopTimeout)
		if err != nil {
			return nil, ErrStopInterrupted
		}
		if m != nil {
			// A directory made at the start does not show that anything was saved.
			if s.StopErr != nil && m.Grid == "" {
				return m, fmt.Errorf("stop mapping: %w", s.StopErr)
			}
			return m, nil
		}
	}
	if lastErr != nil {
		return nil, fmt.Errorf("stop mapping: %w", lastErr)
	}
	return nil, fmt.Errorf(
		"mapping stopped but no map appeared in %s within %s; the robot may still be processing",
		d.Store(), stopTimeout)
}

// StopCommand is the stop command as it would run, for an operator who has to
// run it by hand.
func (s *VendorSession) StopCommand() string {
	argv, _ := s.decl.Command(VerbStop, Values{Name: s.name})
	return strings.Join(argv, " ")
}

// await polls the store until a new map appears, the timeout passes (nil, nil)
// or ctx is cancelled.
func (s *VendorSession) await(ctx context.Context, timeout time.Duration) (*Map, error) {
	deadline := time.Now().Add(timeout)
	for {
		if m := s.decl.appeared(s.before); m != nil {
			return m, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !time.Now().Before(deadline) {
			return nil, nil
		}
		select {
		case <-ctx.Done():
		case <-time.After(stopPoll):
		}
	}
}

// snapshot records which maps the store held, so the one that appears later can
// be identified even though the provider chose its name.
func (d *Declaration) snapshot() (map[string]bool, error) {
	maps, err := d.List()
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(maps))
	for _, m := range maps {
		seen[m.Name] = true
	}
	return seen, nil
}

// appeared returns the map that is in the store now but not in before, newest
// first when more than one is.
func (d *Declaration) appeared(before map[string]bool) *Map {
	maps, err := d.List()
	if err != nil {
		return nil
	}
	var found *Map
	for i := range maps {
		m := maps[i]
		if before[m.Name] {
			continue
		}
		if found == nil || m.Modified.After(found.Modified) {
			found = &m
		}
	}
	return found
}
