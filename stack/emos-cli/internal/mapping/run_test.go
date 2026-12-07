package mapping

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// drivenRun is a run whose session the test plays.
type drivenRun struct {
	*NativeRun
	proc *fakeProcess
	dir  string
	out  io.Writer // the session's output, set once it has started
}

// say writes a line of session output.
func (d *drivenRun) say(line string) { io.WriteString(d.out, line+"\n") }

// saveOnInterrupt makes the session save a grid and exit when asked to stop.
func (d *drivenRun) saveOnInterrupt() {
	d.proc.onInterrupt = func(p *fakeProcess) {
		os.WriteFile(filepath.Join(d.dir, "occ_grid.yaml"), []byte("image: occ_grid.pgm\n"), 0o644)
		p.exit(0)
	}
}

// beginRun starts a run whose session announces its directory, as
// emos_mapping's does, and waits until the robot has to stand still.
func beginRun(t *testing.T) *drivenRun {
	t.Helper()
	store := t.TempDir()
	d := &drivenRun{proc: newFakeProcess(), dir: filepath.Join(store, "office-20260918-101500")}
	start := func(sh string, out io.Writer) (Process, error) {
		if err := os.MkdirAll(d.dir, 0o755); err != nil {
			t.Error(err)
		}
		d.out = out
		io.WriteString(out, "Map directory: "+d.dir+"\n")
		return d.proc, nil
	}
	shorten(t, &killGrace, 10*time.Millisecond)
	d.NativeRun = nativeDecl(store).BeginNative("lite3_plugin:Lite3Plugin", "office", NativeOptions{}, start, io.Discard)
	// Ended with its test, so nothing of it is running during the next.
	t.Cleanup(func() {
		d.Cancel()
		<-d.Done()
	})
	reach(t, d.NativeRun, PhaseSettling)
	return d
}

// reach waits until the run is in phase and returns it there.
func reach(t *testing.T, run *NativeRun, phase Phase) RunState {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		state, changed := run.Watch()
		if state.Phase == phase {
			return state
		}
		if state.Phase.Final() {
			t.Fatalf("the run ended %s (%v), want %s", state.Phase, state.Err, phase)
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("the run is still %s, want %s", state.Phase, phase)
		}
	}
}

// ended waits for the run to end and returns how.
func ended(t *testing.T, run *NativeRun) RunState {
	t.Helper()
	select {
	case <-run.Done():
	case <-time.After(5 * time.Second):
		t.Fatalf("the run has not ended, it is %s", run.State().Phase)
	}
	state := run.State()
	if !state.Phase.Final() {
		t.Fatalf("an ended run is %s", state.Phase)
	}
	return state
}

func shorten(t *testing.T, d *time.Duration, to time.Duration) {
	t.Helper()
	saved := *d
	*d = to
	t.Cleanup(func() { *d = saved })
}

func TestARunGoesFromStartingToASavedMap(t *testing.T) {
	store := t.TempDir()
	dir := filepath.Join(store, "office-20260918-101500")
	proc := newFakeProcess()
	started := make(chan struct{})
	var out io.Writer
	start := func(sh string, w io.Writer) (Process, error) {
		<-started
		os.MkdirAll(dir, 0o755)
		out = w
		io.WriteString(w, "Map directory: "+dir+"\n")
		return proc, nil
	}
	run := nativeDecl(store).BeginNative("lite3_plugin:Lite3Plugin", "office", NativeOptions{}, start, io.Discard)
	if state := run.State(); state.Phase != PhaseStarting || state.Dir != "" {
		t.Fatalf("a run begins starting, got %+v", state)
	}
	close(started)

	if state := reach(t, run, PhaseSettling); state.Dir != dir || state.Tracking {
		t.Errorf("settling = %+v", state)
	}
	io.WriteString(out, "Mapping ready: GLIM is tracking the robot.\n")
	if state := reach(t, run, PhaseMapping); !state.Tracking || len(state.Warnings) != 0 {
		t.Errorf("mapping = %+v", state)
	}

	var whileStopping Phase
	proc.onInterrupt = func(p *fakeProcess) {
		whileStopping = run.State().Phase
		os.WriteFile(filepath.Join(dir, "occ_grid.yaml"), []byte("image: occ_grid.pgm\n"), 0o644)
		p.exit(0)
	}
	run.Save()
	state := ended(t, run)
	if state.Phase != PhaseSaved || state.Err != nil || state.Map == nil || state.Map.Name != "office-20260918-101500" {
		t.Errorf("ended = %+v", state)
	}
	if whileStopping != PhaseSaving {
		t.Errorf("the run was %s while the session stopped, want %s", whileStopping, PhaseSaving)
	}
	run.Save() // a second request changes nothing
	run.Cancel()
	if again := run.State(); again.Phase != PhaseSaved {
		t.Errorf("an ended run changed to %s", again.Phase)
	}
}

func TestARobotThatIsNotTrackedCanStillBeDriven(t *testing.T) {
	shorten(t, &trackingTimeout, 20*time.Millisecond)
	d := beginRun(t)

	state := reach(t, d.NativeRun, PhaseMapping)
	if state.Tracking {
		t.Error("the backend never said it tracks the robot")
	}
	if len(state.Warnings) != 1 || !strings.Contains(state.Warnings[0], "not tracking the robot") {
		t.Errorf("want the operator told to check the sensors, got %q", state.Warnings)
	}

	// Tracking that starts late is still reported.
	_, changed := d.Watch()
	d.say("Mapping ready: GLIM is tracking the robot.")
	<-changed
	if state := d.State(); state.Phase != PhaseMapping || !state.Tracking || len(state.Warnings) != 1 {
		t.Errorf("after tracking started = %+v", state)
	}
}

func TestARunCarriesTheSessionsWarnings(t *testing.T) {
	d := beginRun(t)
	d.say("[INFO] driver started")
	d.say("Mapping warning: no point cloud on /lidar yet")
	d.say("Mapping warning: the IMU is silent")

	state := d.State()
	if len(state.Warnings) != 2 || state.Warnings[0] != "no point cloud on /lidar yet" || state.Warnings[1] != "the IMU is silent" {
		t.Errorf("warnings = %q", state.Warnings)
	}
	// What a caller holds does not change under it.
	d.say("Mapping warning: one more")
	if len(state.Warnings) != 2 {
		t.Errorf("an earlier state grew to %q", state.Warnings)
	}
}

func TestASessionThatEndsByItselfEndsTheRun(t *testing.T) {
	t.Run("with a map", func(t *testing.T) {
		d := beginRun(t)
		os.WriteFile(filepath.Join(d.dir, "occ_grid.yaml"), []byte("image: occ_grid.pgm\n"), 0o644)
		d.proc.exit(0)
		if state := ended(t, d.NativeRun); state.Phase != PhaseSaved || state.Map == nil {
			t.Errorf("ended = %+v", state)
		}
	})
	t.Run("without one", func(t *testing.T) {
		d := beginRun(t)
		d.say("Mapping ready: GLIM is tracking the robot.")
		reach(t, d.NativeRun, PhaseMapping)
		d.proc.exit(sessionNoMap)
		state := ended(t, d.NativeRun)
		if state.Phase != PhaseFailed || !errors.Is(state.Err, ErrNoMapBuilt) || state.Map != nil {
			t.Errorf("ended = %+v", state)
		}
		if state.Dir != d.dir {
			t.Errorf("a failed run should still say where it built, got %q", state.Dir)
		}
	})
}

func TestARunWhoseSessionNeverStarts(t *testing.T) {
	proc := newFakeProcess()
	start := func(sh string, out io.Writer) (Process, error) {
		proc.exit(sessionCannotMap)
		return proc, nil
	}
	run := nativeDecl(t.TempDir()).BeginNative("p:P", "office", NativeOptions{}, start, io.Discard)

	state := ended(t, run)
	var exited *ErrSessionExited
	if state.Phase != PhaseFailed || !errors.As(state.Err, &exited) || state.Dir != "" {
		t.Errorf("ended = %+v", state)
	}
	if err := run.SaveLog(filepath.Join(t.TempDir(), "session.log")); err == nil {
		t.Error("a run without a session has no map to keep a log with")
	}
}

func TestARunThatIsStartingHasNothingToSave(t *testing.T) {
	for name, stop := range map[string]func(*NativeRun){
		"cancel": (*NativeRun).Cancel,
		"save":   (*NativeRun).Save,
	} {
		t.Run(name, func(t *testing.T) {
			proc := newFakeProcess()
			started := make(chan struct{})
			start := func(sh string, out io.Writer) (Process, error) {
				close(started)
				return proc, nil // it never announces a directory
			}
			run := nativeDecl(t.TempDir()).BeginNative("p:P", "office", NativeOptions{}, start, io.Discard)
			<-started
			stop(run)

			state := ended(t, run)
			if state.Phase != PhaseFailed || !errors.Is(state.Err, context.Canceled) {
				t.Errorf("ended = %+v", state)
			}
			if !proc.killed {
				t.Error("the session should be killed")
			}
		})
	}
}

func TestCancellingARunThatIsMappingKillsTheSession(t *testing.T) {
	d := beginRun(t)
	d.say("Mapping ready: GLIM is tracking the robot.")
	reach(t, d.NativeRun, PhaseMapping)

	d.Cancel()
	state := ended(t, d.NativeRun)
	if state.Phase != PhaseFailed || !errors.Is(state.Err, context.Canceled) {
		t.Errorf("ended = %+v", state)
	}
	if !d.proc.killed {
		t.Error("the session should be killed")
	}
}

func TestCancellingARunThatIsSavingGivesUpOnTheMap(t *testing.T) {
	d := beginRun(t)
	interrupted := make(chan struct{})
	d.proc.onInterrupt = func(*fakeProcess) { close(interrupted) } // and it hangs
	d.Save()
	<-interrupted
	if phase := d.State().Phase; phase != PhaseSaving {
		t.Fatalf("the run is %s, want %s", phase, PhaseSaving)
	}

	d.Cancel()
	state := ended(t, d.NativeRun)
	if state.Phase != PhaseFailed || !errors.Is(state.Err, ErrStopInterrupted) {
		t.Errorf("ended = %+v", state)
	}
	if !d.proc.killed {
		t.Error("the session should be killed")
	}
}

func TestARunSavesWhatASettlingSessionHas(t *testing.T) {
	d := beginRun(t)
	d.saveOnInterrupt()
	d.Save()
	if state := ended(t, d.NativeRun); state.Phase != PhaseSaved || state.Tracking {
		t.Errorf("ended = %+v", state)
	}
}

func TestARunSeenInItsLastPhaseIsDone(t *testing.T) {
	d := beginRun(t)
	d.proc.exit(sessionNoMap)
	for {
		state, changed := d.Watch()
		if state.Phase.Final() {
			break
		}
		<-changed
	}
	select {
	case <-d.Done():
	default:
		t.Error("want Done closed by the time the last phase can be seen")
	}
}
