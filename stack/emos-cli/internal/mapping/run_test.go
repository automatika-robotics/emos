package mapping

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// drivenRun is a run whose session the test plays.
type drivenRun struct {
	*Run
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
	d.Run = nativeDecl(store).BeginNative("lite3_plugin:Lite3Plugin", "office", NativeOptions{}, start, io.Discard)
	// Ended with its test, so nothing of it is running during the next.
	t.Cleanup(func() {
		d.Cancel()
		<-d.Done()
	})
	reach(t, d.Run, PhaseSettling)
	return d
}

// reach waits until the run is in phase and returns it there.
func reach(t *testing.T, run *Run, phase Phase) RunState {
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
func ended(t *testing.T, run *Run) RunState {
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

	state := reach(t, d.Run, PhaseMapping)
	if state.Tracking {
		t.Error("the backend never said it tracks the robot")
	}
	if len(state.Warnings) != 1 || !strings.Contains(state.Warnings[0], "not tracking the robot") {
		t.Errorf("want the operator told to check the sensors, got %q", state.Warnings)
	}

	// Tracking that starts late is still reported, and ends that warning only.
	d.say("Mapping warning: the IMU is silent")
	_, changed := d.Watch()
	d.say("Mapping ready: GLIM is tracking the robot.")
	<-changed
	if state := d.State(); state.Phase != PhaseMapping || !state.Tracking || !slices.Equal(state.Warnings, []string{"the IMU is silent"}) {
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
		if state := ended(t, d.Run); state.Phase != PhaseSaved || state.Map == nil {
			t.Errorf("ended = %+v", state)
		}
	})
	t.Run("without one", func(t *testing.T) {
		d := beginRun(t)
		d.say("Mapping ready: GLIM is tracking the robot.")
		reach(t, d.Run, PhaseMapping)
		d.proc.exit(sessionNoMap)
		state := ended(t, d.Run)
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
	for name, stop := range map[string]func(*Run){
		"cancel": (*Run).Cancel,
		"save":   (*Run).Save,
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
	reach(t, d.Run, PhaseMapping)

	d.Cancel()
	state := ended(t, d.Run)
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
	state := ended(t, d.Run)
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
	if state := ended(t, d.Run); state.Phase != PhaseSaved || state.Tracking {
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

// beginVendorRun starts a run on a robot whose tool is rec, and returns a
// func that lets the start command finish.
func beginVendorRun(d *Declaration, rec *recorder) (*Run, func()) {
	started, tool := make(chan struct{}), rec.on(d)
	run := d.BeginVendor("yard", "", func(verb Verb, v Values) error {
		if verb == VerbStart {
			<-started
		}
		return tool(verb, v)
	})
	return run, func() { close(started) }
}

func stops(rec *recorder) int {
	n := 0
	for _, argv := range rec.ran {
		if argv[len(argv)-1] == "stop_mapping" {
			n++
		}
	}
	return n
}

func TestAVendorRunGoesFromStartingToASavedMap(t *testing.T) {
	for _, when := range []string{"start", "stop"} {
		t.Run("the map's directory made at the "+when, func(t *testing.T) {
			fastStop(t, time.Second)
			store := buildStore(t, []string{"old-20260101-100000"}, "", true)
			dir := filepath.Join(store, "yard-20261215-120000")
			rec := &recorder{after: func() {
				if when == "start" {
					os.MkdirAll(dir, 0o755)
				}
			}}
			rec.onStop = func() {
				os.MkdirAll(dir, 0o755)
				os.WriteFile(filepath.Join(dir, "occ_grid.yaml"), []byte("image: x\n"), 0o644)
			}
			run, start := beginVendorRun(sessionDecl(store), rec)
			if phase := run.State().Phase; phase != PhaseStarting {
				t.Errorf("the run begins %s", phase)
			}
			start()
			state := reach(t, run, PhaseMapping)
			if want := map[string]string{"start": dir, "stop": ""}[when]; state.Dir != want {
				t.Errorf("while mapping, the directory is %q, want %q", state.Dir, want)
			}

			run.Save()
			state = ended(t, run)
			if state.Phase != PhaseSaved || state.Map == nil || state.Map.Path != dir || state.Map.Grid == "" || state.Dir != dir {
				t.Errorf("ended = %+v", state)
			}
			if len(state.Warnings) != 0 || stops(rec) != 1 {
				t.Errorf("warnings = %v, stop ran %d times", state.Warnings, stops(rec))
			}
		})
	}
}

func TestAVendorRunEndedWhileStartingIsStillStopped(t *testing.T) {
	// A saved or discarded run waits for the map, which appears a while after
	// the stop command. A cancelled one does not.
	for name, end := range map[string]func(*Run){
		"save": (*Run).Save, "discard": (*Run).Discard, "cancel": (*Run).Cancel,
	} {
		t.Run(name, func(t *testing.T) {
			fastStop(t, time.Minute)
			store := buildStore(t, nil, "", false)
			dir, made := filepath.Join(store, "yard-20261215-120000"), make(chan struct{})
			rec := &recorder{onStop: func() {
				time.AfterFunc(50*time.Millisecond, func() {
					os.MkdirAll(dir, 0o755)
					close(made)
				})
			}}
			run, start := beginVendorRun(sessionDecl(store), rec)
			end(run)
			start()

			state := ended(t, run)
			if name == "cancel" {
				if !errors.Is(state.Err, ErrStopInterrupted) {
					t.Errorf("ended = %+v", state)
				}
			} else if state.Phase != PhaseSaved || state.Dir != dir {
				t.Errorf("ended = %+v", state)
			}
			<-made
			if stops(rec) != 1 {
				t.Errorf("the tool was run with %v, want it stopped once", rec.ran)
			}
		})
	}
}

func TestCancellingAVendorRunStopsItAndDoesNotWaitForTheMap(t *testing.T) {
	fastStop(t, time.Minute)
	rec := &recorder{}
	run, start := beginVendorRun(sessionDecl(buildStore(t, nil, "", false)), rec)
	start()
	reach(t, run, PhaseMapping)
	run.Cancel()
	if state := ended(t, run); state.Phase != PhaseFailed || !errors.Is(state.Err, ErrStopInterrupted) {
		t.Errorf("ended = %+v", state)
	}
	if stops(rec) != 1 {
		t.Errorf("stop ran %d times, want 1", stops(rec))
	}
}

func TestAVendorRunSaysWhenTheStopCommandFailed(t *testing.T) {
	// The map's directory is there from the start, so only its grid shows that
	// the map was saved.
	for phase, grid := range map[Phase]bool{PhaseSaved: true, PhaseFailed: false} {
		t.Run(string(phase), func(t *testing.T) {
			fastStop(t, time.Second)
			store := buildStore(t, nil, "", false)
			dir := filepath.Join(store, "yard-20261215-120000")
			rec := &recorder{failFor: "stop_mapping"}
			rec.after = func() { os.MkdirAll(dir, 0o755) }
			run, start := beginVendorRun(sessionDecl(store), rec)
			start()
			reach(t, run, PhaseMapping)
			if grid {
				os.WriteFile(filepath.Join(dir, "occ_grid.yaml"), []byte("image: x\n"), 0o644)
			}
			run.Save()
			state := ended(t, run)
			if state.Phase != phase || state.Dir != dir || len(state.Warnings) != 1 ||
				!strings.Contains(state.Warnings[0], "may still be mapping") ||
				!strings.Contains(state.Warnings[0], "'sudo drmap stop_mapping'") {
				t.Errorf("ended = %+v", state)
			}
			if phase == PhaseFailed && state.Err.Error() != "stop mapping: vendor tool failed" {
				t.Errorf("error = %v", state.Err)
			}
		})
	}
}

func TestAVendorRunWhoseStartFailsIsNotStopped(t *testing.T) {
	rec := &recorder{failFor: "mapping"}
	run, start := beginVendorRun(sessionDecl(buildStore(t, nil, "", false)), rec)
	start()
	if state := ended(t, run); state.Phase != PhaseFailed || state.Err.Error() != "start mapping: vendor tool failed" {
		t.Errorf("ended = %+v", state)
	}
	if stops(rec) != 0 {
		t.Error("nothing was started, so there is nothing to stop")
	}
}
