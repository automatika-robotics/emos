package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/automatika-robotics/emos-cli/internal/config"
	"github.com/automatika-robotics/emos-cli/internal/mapping"
	"github.com/automatika-robotics/emos-cli/internal/plugin"
	"github.com/automatika-robotics/emos-cli/internal/runner"
)

type startMapSessionBody struct {
	Name        string `json:"name"`
	Environment string `json:"environment"`
	Debug       bool   `json:"debug,omitempty"`
	RMW         string `json:"rmw,omitempty"`
}

// mapStopGrace is how long a session that is mapping has to save its map when
// the daemon stops, before it is ended.
var mapStopGrace = 15 * time.Second

// mapProgressInterval is how often an event stream looks for a new picture.
var mapProgressInterval = 2 * time.Second

// errBackendMissing ends a session on a robot whose install has no SLAM
// backend.
var errBackendMissing = errors.New(
	"the mapping backend (GLIM) is not installed: run 'emos map setup' in a terminal on the robot")

// handleMapSessionsList returns the running session, if there is one, then
// the last one that ended.
func (s *Server) handleMapSessionsList(w http.ResponseWriter, r *http.Request) {
	sessions := s.mapSessions.all()
	views := make([]MapSessionView, 0, len(sessions))
	for _, ms := range sessions {
		views = append(views, ms.view())
	}
	writeJSON(w, http.StatusOK, views)
}

// findMapSession resolves the session a request names, answering the request
// itself when there is none.
func (s *Server) findMapSession(w http.ResponseWriter, r *http.Request) (*MapSession, bool) {
	ms := s.mapSessions.find(chi.URLParam(r, "id"))
	if ms == nil {
		writeErr(w, http.StatusNotFound, codeNotFound, "mapping session not found")
		return nil, false
	}
	return ms, true
}

func (s *Server) handleMapSessionGet(w http.ResponseWriter, r *http.Request) {
	if ms, ok := s.findMapSession(w, r); ok {
		writeJSON(w, http.StatusOK, ms.view())
	}
}

// handleMapSessionStart starts a mapping session, run by EMOS or by the
// robot's own software.
func (s *Server) handleMapSessionStart(w http.ResponseWriter, r *http.Request) {
	var body startMapSessionBody
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, codeBadRequest, err.Error())
		return
	}
	cfg := config.LoadConfig()
	decl, ok := mapStoreOf(w, cfg)
	if !ok {
		return
	}
	if decl.Kind == mapping.KindVendor {
		if err := decl.CanStart(); err != nil {
			writeErr(w, http.StatusNotImplemented, codeUnsupported, err.Error())
			return
		}
		if !refuseUnmanaged(w, decl) {
			return
		}
		// Both are for sessions EMOS runs itself.
		body.Debug, body.RMW = false, ""
	} else if mapping.NativeSupported(cfg.Mode) != nil {
		writeErr(w, http.StatusNotImplemented, codeUnsupported,
			"EMOS builds this robot's maps itself, which a container install cannot do in this version. "+
				"Map from a pixi or native EMOS install on the robot.")
		return
	}
	if err := mapping.CheckName(body.Name); err != nil {
		writeErr(w, http.StatusBadRequest, codeBadRequest, err.Error())
		return
	}
	if choices := decl.EnvironmentChoices(); len(choices) == 0 {
		// The robot's own software has no such setting.
		body.Environment = ""
	} else if !slices.Contains(choices, body.Environment) {
		writeErr(w, http.StatusBadRequest, codeBadRequest, "invalid environment")
		return
	}
	if body.RMW != "" && !runner.ValidRMW(body.RMW) {
		writeErr(w, http.StatusBadRequest, codeBadRequest, "invalid rmw implementation")
		return
	}

	ms := newMapSession(body, runner.LogFilePath("map-"+body.Name))
	// Claimed under workMu
	s.workMu.Lock()
	var refusal string
	code := codeAlreadyRunning
	switch {
	case plugin.Busy():
		refusal, code = "plugins are being installed, updated or removed; try again once that finishes", codeConflict
	case s.runtime.Current() != nil:
		refusal = "a recipe is running; stop it before mapping"
	case !s.mapSessions.claim(ms):
		refusal = "a mapping session is already running"
	}
	s.workMu.Unlock()
	if refusal != "" {
		writeErr(w, http.StatusConflict, code, refusal)
		return
	}

	accepted := ms.view()
	s.goTracked(func() { s.runMapSession(ms, cfg, decl) })
	writeJSON(w, http.StatusAccepted, accepted)
}

// runMapSession takes a session from its start to its end.
func (s *Server) runMapSession(ms *MapSession, cfg *config.EMOSConfig, decl *mapping.Declaration) {
	// Last, so nothing else starts while this session's environment is still
	// being torn down.
	defer s.mapSessions.release(ms)

	// fail ends a session that never ran.
	fail := func(err error) {
		s.endMapSession(ms, decl, nil, mapping.RunState{Phase: mapping.PhaseFailed, Err: err})
	}
	logf, err := runner.OpenLog(ms.LogPath)
	if err != nil {
		fail(fmt.Errorf("open log file: %w", err))
		return
	}
	defer logf.Close()
	step := func(format string, a ...any) {
		fmt.Fprintf(logf, "[setup] "+format+"\n", a...)
	}
	checkpoint := func(stage string) error {
		select {
		case <-ms.stop:
			step("stopped")
			return errMapSessionStopped
		default:
			step("%s", stage)
			return nil
		}
	}

	if decl.Kind == mapping.KindVendor {
		if err := checkpoint("starting the robot's own mapping software"); err != nil {
			fail(err)
			return
		}
		tool := func(verb mapping.Verb, v mapping.Values) error {
			var said bytes.Buffer
			step("running the robot's %s command", verb)
			err := mapping.HelperRunner(decl, mapping.HelperSocket, io.MultiWriter(logf, &said))(verb, v)
			if err != nil {
				err = withLastLine(err, &said)
				step("ERROR: %s", err)
			}
			return err
		}
		s.followMapSession(ms, decl, decl.BeginVendor(ms.Name, ms.Environment, tool))
		return
	}

	step("preparing mapping: name=%s, environment=%s, rmw=%s", ms.Name, ms.Environment, runner.RMWLabel(ms.RMW))
	prepared, err := runner.Prepare(cfg, ms.RMW, nil, checkpoint)
	if err != nil {
		step("ERROR: %s", err)
		fail(err)
		return
	}
	defer prepared.Close()
	start := func(shell string, out io.Writer) (mapping.Process, error) {
		return prepared.Start("starting mapping", shell, out)
	}
	installed, err := mapping.BackendInstalled(start)
	if err == nil && !installed {
		err = errBackendMissing
	}
	if err != nil {
		step("ERROR: %s", err)
		fail(err)
		return
	}

	opts := mapping.NativeOptions{Env: ms.Environment, Debug: ms.Debug}
	s.followMapSession(ms, decl, decl.BeginNative(cfg.Plugin.EntryPoint, ms.Name, opts, start, logf))
}

// followMapSession records where run has got to, until it has ended.
func (s *Server) followMapSession(ms *MapSession, decl *mapping.Declaration, run *mapping.Run) {
	ms.attach(run)
	for {
		state, changed := run.Watch()
		if state.Phase.Final() {
			s.endMapSession(ms, decl, run, state)
			return
		}
		ms.follow(state)
		<-changed
	}
}

// endMapSession records how a session ended. A discarded one leaves no
// directory, whatever it had got to.
func (s *Server) endMapSession(ms *MapSession, decl *mapping.Declaration, run *mapping.Run, state mapping.RunState) {
	discard := ms.close()
	phase, dir, problem, hint := string(state.Phase), state.Dir, "", ""
	if state.Err != nil {
		problem = state.Err.Error()
	}
	if errors.Is(state.Err, mapping.ErrNoMapBuilt) {
		hint = mapping.NoMapAdvice
	}
	switch {
	case discard:
		phase, hint = mapPhaseDiscarded, ""
		// Software of the robot's own that did not stop is still mapping.
		if decl.Kind == mapping.KindNative || run == nil {
			problem = ""
		}
		if dir == "" {
			break
		}
		var missing *mapping.ErrNoSuchMap
		var said bytes.Buffer
		err := decl.Remove(filepath.Base(dir), mapping.HelperRunner(decl, mapping.HelperSocket, &said))
		if err != nil && !errors.As(err, &missing) {
			problem = "the session's directory could not be removed: " + withLastLine(err, &said).Error()
		} else {
			dir = ""
		}
	case ms.Debug && run != nil && dir != "":
		if err := run.SaveLog(ms.LogPath); err != nil {
			s.log.Warn("mapping: the session's log was not kept with the map", "err", err)
		}
	case state.Map != nil && state.Map.Grid == "":
		state.Warnings = append(state.Warnings, "The map has no occupancy grid yet, so a recipe cannot load it. "+
			"The robot may still be processing it.")
	}
	ms.finish(phase, dir, problem, hint, state)
	s.log.Info("mapping session ended", "id", ms.ID, "name", ms.Name, "phase", phase)
}

// handleMapSessionSave asks the session to stop and save its map. Saving
// happens in the background.
func (s *Server) handleMapSessionSave(w http.ResponseWriter, r *http.Request) {
	ms, ok := s.findMapSession(w, r)
	if !ok {
		return
	}
	if err := ms.save(); err != nil {
		writeErr(w, http.StatusConflict, codeConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, ms.view())
}

// handleMapSessionDiscard ends the session without a map and removes what it
// had built.
func (s *Server) handleMapSessionDiscard(w http.ResponseWriter, r *http.Request) {
	ms, ok := s.findMapSession(w, r)
	if !ok {
		return
	}
	if err := ms.giveUp(); err != nil {
		writeErr(w, http.StatusConflict, codeConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, ms.view())
}

// handleMapSessionEvents streams the session as SSE.
func (s *Server) handleMapSessionEvents(w http.ResponseWriter, r *http.Request) {
	ms, ok := s.findMapSession(w, r)
	if !ok {
		return
	}
	stream := NewSSEStream(w)
	if stream == nil {
		writeErr(w, http.StatusInternalServerError, codeInternal, "streaming unsupported")
		return
	}
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	// The picture changes on disk. nothing announces it.
	progress := time.NewTicker(mapProgressInterval)
	defer progress.Stop()

	var sent []byte
	for {
		view, changed := ms.watch()
		body, err := json.Marshal(view)
		if err != nil {
			return
		}
		if view.EndedAt != nil {
			_ = stream.SendNamed("end", json.RawMessage(body))
			return
		}
		if !bytes.Equal(body, sent) {
			if err := stream.SendNamed("session", json.RawMessage(body)); err != nil {
				return
			}
			sent = body
		}
		select {
		case <-r.Context().Done():
			return
		case <-changed:
		case <-progress.C:
		case <-heartbeat.C:
			if err := stream.Heartbeat(); err != nil {
				return
			}
		}
	}
}
