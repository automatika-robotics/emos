package server

import (
	"errors"
	"path/filepath"
	"sync"
	"time"

	"github.com/automatika-robotics/emos-cli/internal/mapping"
)

// mapPhaseDiscarded is map.Phase where a session the operator gave up on ends
const mapPhaseDiscarded = "discarded"

// MapSessionView is the wire shape of a mapping session.
type MapSessionView struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Environment string `json:"environment"`
	Debug       bool   `json:"debug"`
	RMW         string `json:"rmw"`
	// Phase is starting, settling (the robot has to stand still), mapping or
	// saving, and ends as saved, failed or discarded.
	Phase string `json:"phase"`
	// Tracking is true once the backend tracks the robot.
	Tracking  bool       `json:"tracking"`
	Warnings  []string   `json:"warnings"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	// Map is the map's name in the store, once the session has made its
	// directory. /maps/{map}/image is its picture so far.
	Map      string           `json:"map,omitempty"`
	Progress *MapProgressView `json:"progress,omitempty"`
	Error    string           `json:"error,omitempty"`
	// Hint is what the operator can check about Error, when there is something.
	Hint    string `json:"hint,omitempty"`
	LogPath string `json:"log_path"`
}

// MapProgressView is how far the map being built has come.
type MapProgressView struct {
	Points int `json:"points"`
	// UpdatedAt is when the picture was last redrawn.
	UpdatedAt time.Time `json:"updated_at"`
}

var (
	errMapSessionEnded   = errors.New("the mapping session has ended")
	errMapSessionNotYet  = errors.New("the mapping session is still starting, so there is nothing to save yet")
	errMapSessionStopped = errors.New("mapping was stopped before it started")
)

// MapSession is the daemon's record of a mapping session started from the
// dashboard.
type MapSession struct {
	ID          string
	Name        string
	Environment string
	Debug       bool
	RMW         string
	StartedAt   time.Time
	LogPath     string

	mu       sync.Mutex
	phase    string
	dir      string
	tracking bool
	warnings []string
	progress *mapping.Progress
	err      string
	hint     string
	endedAt  time.Time
	run      *mapping.Run  // nil until the environment is ready
	discard  bool          // asked to be discarded
	closing  bool          // ending: takes no more requests
	changed  chan struct{} // closed, and replaced, at every change
	stop     chan struct{} // closed to stop a session that has no run yet
}

func newMapSession(body startMapSessionBody, logPath string) *MapSession {
	return &MapSession{
		ID:          newID(),
		Name:        body.Name,
		Environment: body.Environment,
		Debug:       body.Debug,
		RMW:         body.RMW,
		StartedAt:   time.Now(),
		LogPath:     logPath,
		phase:       string(mapping.PhaseStarting),
		changed:     make(chan struct{}),
		stop:        make(chan struct{}),
	}
}

// update changes the session and wakes whoever watches it.
func (ms *MapSession) update(change func()) {
	ms.mu.Lock()
	change()
	close(ms.changed)
	ms.changed = make(chan struct{})
	ms.mu.Unlock()
}

// watch returns the session as it is now, and a channel that closes when it
// next changes.
func (ms *MapSession) watch() (MapSessionView, <-chan struct{}) {
	ms.mu.Lock()
	dir, ended := ms.dir, !ms.endedAt.IsZero()
	ms.mu.Unlock()
	// Read outside the lock. A read that catches the session rewriting the
	// file keeps the last one.
	var progress *mapping.Progress
	if dir != "" && !ended {
		progress = mapping.ReadProgress(dir)
	}

	ms.mu.Lock()
	defer ms.mu.Unlock()
	if progress != nil && ms.dir == dir {
		ms.progress = progress
	}
	view := MapSessionView{
		ID:          ms.ID,
		Name:        ms.Name,
		Environment: ms.Environment,
		Debug:       ms.Debug,
		RMW:         ms.RMW,
		Phase:       ms.phase,
		Tracking:    ms.tracking,
		Warnings:    append([]string{}, ms.warnings...),
		StartedAt:   ms.StartedAt,
		Error:       ms.err,
		Hint:        ms.hint,
		LogPath:     ms.LogPath,
	}
	if ms.dir != "" {
		view.Map = filepath.Base(ms.dir)
		if ms.progress != nil {
			view.Progress = &MapProgressView{Points: ms.progress.Points, UpdatedAt: ms.progress.Updated}
		}
	}
	if !ms.endedAt.IsZero() {
		ended := ms.endedAt
		view.EndedAt = &ended
	}
	return view, ms.changed
}

func (ms *MapSession) view() MapSessionView {
	view, _ := ms.watch()
	return view
}

// attach hands the session its run. One stopped while its environment was
// being prepared has nothing to map.
func (ms *MapSession) attach(run *mapping.Run) {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	ms.run = run
	select {
	case <-ms.stop:
		if ms.discard {
			run.Discard()
		} else {
			run.Cancel()
		}
	default:
	}
}

// follow records where the run has got to.
func (ms *MapSession) follow(state mapping.RunState) {
	ms.update(func() {
		ms.phase = string(state.Phase)
		ms.dir, ms.tracking, ms.warnings = state.Dir, state.Tracking, state.Warnings
	})
}

// building returns the name of the map the session is building, or "".
func (ms *MapSession) building() string {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if ms.dir == "" || !ms.endedAt.IsZero() {
		return ""
	}
	return filepath.Base(ms.dir)
}

// save asks a session that is mapping to stop and save its map.
func (ms *MapSession) save() error {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	switch {
	case ms.closing || ms.discard:
		return errMapSessionEnded
	case ms.run == nil || ms.phase == string(mapping.PhaseStarting):
		return errMapSessionNotYet
	}
	ms.run.Save()
	return nil
}

// giveUp ends the session without a map. Its directory goes when it has
// ended.
func (ms *MapSession) giveUp() error {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if ms.closing {
		return errMapSessionEnded
	}
	ms.discard = true
	closeOnce(ms.stop)
	if ms.run != nil {
		ms.run.Discard()
	}
	return nil
}

// shutdown stops the session with the daemon. One that is mapping saves what
// it has, and is ended once grace has passed.
func (ms *MapSession) shutdown(grace time.Duration) {
	ms.mu.Lock()
	run := ms.run
	closeOnce(ms.stop)
	ms.mu.Unlock()
	if run == nil {
		return
	}
	run.Save()
	go func() {
		select {
		case <-run.Done():
		case <-time.After(grace):
			run.Cancel()
		}
	}()
}

// close stops the session taking requests, and reports whether it was asked
// to be discarded.
func (ms *MapSession) close() (discard bool) {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	ms.closing = true
	return ms.discard
}

// finish records how the session ended.
func (ms *MapSession) finish(phase, dir, problem, hint string, state mapping.RunState) {
	ms.update(func() {
		ms.phase, ms.dir, ms.err, ms.hint = phase, dir, problem, hint
		ms.tracking, ms.warnings = state.Tracking, state.Warnings
		ms.endedAt = time.Now()
	})
}

// mapSessions holds the one mapping session that may run, and the last one
// that ended. The zero value is ready to use.
type mapSessions struct {
	mu      sync.Mutex
	current *MapSession
	last    *MapSession
}

// claim makes ms the running session, unless there is one.
func (m *mapSessions) claim(ms *MapSession) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.current != nil {
		return false
	}
	m.current = ms
	return true
}

// release ends ms's claim.
func (m *mapSessions) release(ms *MapSession) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.current == ms {
		m.current, m.last = nil, ms
	}
}

// active returns the running session, or nil.
func (m *mapSessions) active() *MapSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.current
}

// find returns the running or the last session by id, or nil.
func (m *mapSessions) find(id string) *MapSession {
	for _, ms := range m.all() {
		if ms.ID == id {
			return ms
		}
	}
	return nil
}

// all returns the running session, then the last one that ended.
func (m *mapSessions) all() []*MapSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*MapSession
	for _, ms := range []*MapSession{m.current, m.last} {
		if ms != nil {
			out = append(out, ms)
		}
	}
	return out
}
