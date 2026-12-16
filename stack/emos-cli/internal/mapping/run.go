package mapping

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"
)

// Phase is how far a mapping run has come.
type Phase string

const (
	// PhaseStarting lasts until the session has announced the map's directory.
	PhaseStarting Phase = "starting"
	// PhaseSettling is when the robot has to stand still and the backend is
	// finding which way is down.
	PhaseSettling Phase = "settling"
	// PhaseMapping is when the robot can be driven.
	PhaseMapping Phase = "mapping"
	// PhaseSaving is the session stopping and saving its map.
	PhaseSaving Phase = "saving"
	// PhaseSaved and PhaseFailed are where a run ends.
	PhaseSaved  Phase = "saved"
	PhaseFailed Phase = "failed"
)

// Final reports whether a run in this phase has ended.
func (p Phase) Final() bool { return p == PhaseSaved || p == PhaseFailed }

// RunState is a mapping run at one moment.
type RunState struct {
	Phase Phase
	// Dir is the directory the map is built in, known once the run has left
	// PhaseStarting with a session.
	Dir string
	// Tracking is true once the backend tracks the robot.
	Tracking bool
	// Warnings are what the operator should see while driving, oldest first.
	Warnings []string
	// Map is the saved map, in PhaseSaved.
	Map *Map
	// Err is why there is no map, in PhaseFailed.
	Err error
}

// trackingTimeout is how long the backend gets to track the robot before the
// operator is told to check the sensors, and may drive anyway.
var trackingTimeout = 60 * time.Second

// killGrace is how long a killed session gets to be gone.
var killGrace = 5 * time.Second

// Run follows a mapping session from its start to its end, for whoever shows
// it to the operator.
type Run struct {
	mu      sync.Mutex
	state   RunState
	changed chan struct{} // closed, and replaced, at every change
	session *NativeSession
	vendor  bool // the robot's own software maps

	save     chan struct{} // closed by Save
	saveOnce sync.Once
	cancel   context.CancelFunc
	done     chan struct{}
}

// BeginNative starts a mapping session as StartNative does, and follows it to
// its end. It returns at once, with the run in PhaseStarting.
func (d *Declaration) BeginNative(entryPoint, name string, opts NativeOptions, start Starter, out io.Writer) *Run {
	return d.begin(func(ctx context.Context, r *Run) (*Map, error) {
		return r.followNative(ctx, d, entryPoint, name, opts, start, out)
	})
}

// BeginVendor starts a mapping session as StartVendor does, and follows it to
// its end. It returns at once, with the run in PhaseStarting.
//
// The robot's own software can only be started and stopped, so however the
// run is ended, the declared stop is run.
func (d *Declaration) BeginVendor(name, env string, run Runner) *Run {
	return d.begin(func(ctx context.Context, r *Run) (*Map, error) {
		return r.followVendor(ctx, d, name, env, run)
	})
}

func (d *Declaration) begin(follow func(context.Context, *Run) (*Map, error)) *Run {
	ctx, cancel := context.WithCancel(context.Background())
	r := &Run{
		state:   RunState{Phase: PhaseStarting},
		changed: make(chan struct{}),
		vendor:  d.Kind == KindVendor,
		save:    make(chan struct{}),
		cancel:  cancel,
		done:    make(chan struct{}),
	}
	go func() {
		defer cancel()
		built, err := follow(ctx, r)
		// Done closes with the last change, so whoever sees one sees the other.
		r.update(func(s *RunState) {
			s.Phase, s.Map, s.Err = PhaseSaved, built, nil
			if err != nil {
				s.Phase, s.Map, s.Err = PhaseFailed, nil, err
			}
			close(r.done)
		})
	}()
	return r
}

// followNative takes a session EMOS runs itself through its phases and returns
// how it ended.
func (r *Run) followNative(ctx context.Context, d *Declaration, entryPoint, name string, opts NativeOptions, start Starter, out io.Writer) (*Map, error) {
	session, err := d.StartNative(ctx, entryPoint, name, opts, start, out, r.warn)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.session = session
	r.mu.Unlock()
	r.update(func(s *RunState) { s.Phase, s.Dir = PhaseSettling, session.Dir })

	timeout := time.NewTimer(trackingTimeout)
	defer timeout.Stop()
	ready := session.Ready()
	untracked := fmt.Sprintf("Mapping is not tracking the robot after %.0f s. "+
		"Check that the LiDAR and IMU are publishing. You can drive, but the map may come out tilted.",
		trackingTimeout.Seconds())
	for {
		select {
		case <-ready:
			ready = nil
			r.update(func(s *RunState) {
				s.Phase, s.Tracking = PhaseMapping, true
				s.Warnings = slices.DeleteFunc(s.Warnings, func(w string) bool { return w == untracked })
			})
		case <-timeout.C:
			r.update(func(s *RunState) {
				if s.Phase != PhaseSettling {
					return
				}
				s.Phase = PhaseMapping
				s.Warnings = append(s.Warnings, untracked)
			})
		case <-session.Done():
			return session.Result()
		case <-r.save:
			r.update(func(s *RunState) { s.Phase = PhaseSaving })
			return session.Stop(ctx)
		case <-ctx.Done():
			session.proc.Kill()
			select {
			case <-session.Done():
			case <-time.After(killGrace):
			}
			return nil, ctx.Err()
		}
	}
}

// followVendor takes a session of the robot's own software through its phases
// and returns how it ended.
func (r *Run) followVendor(ctx context.Context, d *Declaration, name, env string, run Runner) (*Map, error) {
	session, err := d.StartVendor(name, env, run)
	if err != nil {
		return nil, err
	}
	// Some tools make the map's directory at the start, others when they save.
	dir := ""
	if m := d.appeared(session.before); m != nil {
		dir = m.Path
	}
	r.update(func(s *RunState) { s.Phase, s.Dir = PhaseMapping, dir })

	select {
	case <-r.save:
	case <-ctx.Done():
	}
	r.update(func(s *RunState) { s.Phase = PhaseSaving })
	built, err := session.Stop(ctx)
	if built != nil {
		r.update(func(s *RunState) { s.Dir = built.Path })
	}
	if session.StopErr != nil {
		r.warn(fmt.Sprintf("The robot's stop command failed, so the robot may still be mapping. "+
			"To stop it, run '%s' in a terminal on the robot.", session.StopCommand()))
	}
	return built, err
}

// update changes the run's state and wakes whoever watches it.
func (r *Run) update(change func(*RunState)) {
	r.mu.Lock()
	change(&r.state)
	close(r.changed)
	r.changed = make(chan struct{})
	r.mu.Unlock()
}

func (r *Run) warn(line string) {
	r.update(func(s *RunState) { s.Warnings = append(s.Warnings, line) })
}

// Watch returns the run as it is now, and a channel that closes when it next
// changes.
func (r *Run) Watch() (RunState, <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.state
	state.Warnings = append([]string(nil), state.Warnings...)
	return state, r.changed
}

// State returns the run as it is now.
func (r *Run) State() RunState {
	state, _ := r.Watch()
	return state
}

// Done closes when the run has ended, whether or not it was asked to.
func (r *Run) Done() <-chan struct{} { return r.done }

// Save asks the session to stop and save its map. A native run that is still
// starting has nothing to save, and is cancelled.
func (r *Run) Save() {
	if !r.vendor && r.State().Phase == PhaseStarting {
		r.Cancel()
		return
	}
	r.saveOnce.Do(func() { close(r.save) })
}

// Cancel ends the run at once, without a map. One that is saving stops saving.
// A vendor's software is stopped, and the map it saves is not waited for.
func (r *Run) Cancel() { r.cancel() }

// Discard ends a run whose map is not wanted. A vendor's software is stopped
// as for Save, and leaves a map in Dir for the caller to delete.
func (r *Run) Discard() {
	if r.vendor {
		r.Save()
		return
	}
	r.Cancel()
}

// SaveLog keeps a copy of the session's log, written at path, with the map.
func (r *Run) SaveLog(path string) error {
	r.mu.Lock()
	session := r.session
	r.mu.Unlock()
	if session == nil {
		return errors.New("the mapping session never started")
	}
	return session.SaveLog(path)
}
