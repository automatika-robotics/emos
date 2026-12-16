package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/automatika-robotics/emos-cli/internal/config"
	"github.com/automatika-robotics/emos-cli/internal/mapping"
	"github.com/automatika-robotics/emos-cli/internal/plugin"
)

// stubSession stands in for emos_mapping.session: it prints what the real one
// prints and leaves the files the real one leaves. STUB_SCENARIO picks how it
// goes.
const stubSession = `import argparse, os, signal, sys, time

p = argparse.ArgumentParser()
p.add_argument("--plugin"); p.add_argument("--name"); p.add_argument("--env")
p.add_argument("--debug", action="store_true")
a = p.parse_args()
scenario = os.environ.get("STUB_SCENARIO", "normal")
d = os.path.join(os.environ["STUB_STORE"], a.name + "-20261207-150000")

def write(name, content):
    with open(os.path.join(d, name), "wb") as f:
        f.write(content)

def stop(*_):
    print("stopping", flush=True)
    if scenario == "no-map":
        sys.exit(1)
    write("occ_grid.pgm", b"P5\n2 1\n255\n\xfe\x00")
    write("occ_grid.yaml", b"image: occ_grid.pgm\nresolution: 0.05\norigin: [0.0, 0.0, 0.0]\n"
          b"negate: 0\noccupied_thresh: 0.65\nfree_thresh: 0.196\n")
    sys.exit(0)

signal.signal(signal.SIGINT, signal.SIG_IGN if scenario == "will-not-stop" else stop)
print("session for %s env=%s debug=%s" % (a.plugin, a.env, a.debug), flush=True)
if scenario == "cannot-map":
    sys.exit(2)
if scenario == "never-starts":
    time.sleep(3600)
os.makedirs(d)
print("Map directory: " + d, flush=True)
print("Mapping warning: no point cloud on /lidar yet", flush=True)
if scenario == "keeps-settling":
    time.sleep(3600)
write("preview.png", b"\x89PNG\r\n\x1a\nthe map so far")
write("state.json", b'{"points": 48211, "elapsed_s": 3.5}')
print("Mapping ready: GLIM is tracking the robot.", flush=True)
if scenario == "dies":
    sys.exit(3)
time.sleep(3600)
`

// newMappingServer returns a test server on a pixi install whose pixi just
// runs the command it is given, with a robot plugin that maps natively and
// the stub session in place of the real one. It returns the map store too.
func newMappingServer(t *testing.T, scenario string) (*Server, string) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is needed to run the stand-in session")
	}
	s := newTestServer(t, true)
	store := filepath.Join(config.HomeDir, "emos", "maps")

	bin := t.TempDir()
	// pixi run --manifest-path <toml> <command...>
	must(t, os.WriteFile(filepath.Join(bin, "pixi"), []byte("#!/bin/sh\nshift 3\nexec \"$@\"\n"), 0o755))
	// The backend check: ros2 pkg prefix glim_ros
	must(t, os.WriteFile(filepath.Join(bin, "ros2"),
		[]byte("#!/bin/sh\n[ \"$STUB_SCENARIO\" = no-backend ] && exit 1\necho /stub/glim_ros\n"), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("STUB_SCENARIO", scenario)
	t.Setenv("STUB_STORE", store)

	python := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(python, "emos_mapping"), 0o755))
	must(t, os.WriteFile(filepath.Join(python, "emos_mapping", "__init__.py"), nil, 0o644))
	must(t, os.WriteFile(filepath.Join(python, "emos_mapping", "session.py"), []byte(stubSession), 0o644))

	project := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(project, "install"), 0o755))
	must(t, os.WriteFile(filepath.Join(project, "pixi.toml"), nil, 0o644))
	must(t, os.WriteFile(filepath.Join(project, "install", "setup.sh"),
		[]byte("export PYTHONPATH='"+python+"'\n"), 0o644))

	must(t, config.SaveConfig(&config.EMOSConfig{
		Mode: config.ModePixi, ROSDistro: "jazzy", PixiProjectDir: project,
		Plugin: &config.PluginInfo{Slug: "robot_plugin", EntryPoint: "robot:Robot",
			Role: config.RoleRobot, Describe: json.RawMessage(nativeMappingDescribe)},
	}))
	return s, store
}

func startMapSession(t *testing.T, s *Server, body map[string]any) MapSessionView {
	t.Helper()
	rec := httpServe(t, s, jsonRequest(t, http.MethodPost, "/api/v1/mapping/sessions", body))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("start mapping: status %d: %s", rec.Code, rec.Body.String())
	}
	var view MapSessionView
	jsonBody(t, rec, &view)
	return view
}

var officeIndoor = map[string]any{"name": "office", "environment": "indoor"}

func mapSession(t *testing.T, s *Server, id string) MapSessionView {
	t.Helper()
	rec := get(t, s, "/mapping/sessions/"+id)
	if rec.Code != http.StatusOK {
		t.Fatalf("get session: status %d: %s", rec.Code, rec.Body.String())
	}
	var view MapSessionView
	jsonBody(t, rec, &view)
	return view
}

// waitForPhase waits until the session is in phase and returns it there.
func waitForPhase(t *testing.T, s *Server, id, phase string) MapSessionView {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		view := mapSession(t, s, id)
		if view.Phase == phase {
			return view
		}
		if view.EndedAt != nil || time.Now().After(deadline) {
			log, _ := os.ReadFile(view.LogPath)
			t.Fatalf("the session is %s (%s), want %s; its log:\n%s", view.Phase, view.Error, phase, log)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// waitForSessionEnd waits for the session to end in phase, and for everything
// it started to be done.
func waitForSessionEnd(t *testing.T, s *Server, id, phase string) MapSessionView {
	t.Helper()
	view := waitForPhase(t, s, id, phase)
	if view.EndedAt == nil {
		t.Fatalf("a session that is %s should have ended", phase)
	}
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the session's goroutines did not finish")
	}
	if s.mapSessions.active() != nil {
		t.Error("an ended session still holds the robot")
	}
	return view
}

func sessionRequest(t *testing.T, s *Server, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	return httpServe(t, s, httptest.NewRequest(method, "/api/v1/mapping/sessions/"+path, nil))
}

func TestAMappingSessionGoesFromStartToASavedMap(t *testing.T) {
	s, store := newMappingServer(t, "normal")

	started := startMapSession(t, s, officeIndoor)
	if started.ID == "" || started.Phase != "starting" || started.Name != "office" ||
		started.Environment != "indoor" || started.Map != "" || started.EndedAt != nil {
		t.Errorf("accepted = %+v", started)
	}

	view := waitForPhase(t, s, started.ID, "mapping")
	if !view.Tracking || view.Map != "office-20261207-150000" {
		t.Errorf("mapping = %+v", view)
	}
	if len(view.Warnings) != 1 || view.Warnings[0] != "no point cloud on /lidar yet" {
		t.Errorf("warnings = %q", view.Warnings)
	}
	if view.Progress == nil || view.Progress.Points != 48211 || view.Progress.UpdatedAt.IsZero() {
		t.Errorf("progress = %+v", view.Progress)
	}
	// The picture so far is the map's own picture.
	if rec := get(t, s, "/maps/"+view.Map+"/image"); rec.Code != http.StatusOK ||
		!strings.HasSuffix(rec.Body.String(), "the map so far") {
		t.Errorf("the picture so far = %d %q", rec.Code, rec.Body.String())
	}

	var sessions []MapSessionView
	jsonBody(t, get(t, s, "/mapping/sessions"), &sessions)
	if len(sessions) != 1 || sessions[0].ID != started.ID {
		t.Errorf("sessions = %+v", sessions)
	}

	rec := sessionRequest(t, s, http.MethodPost, started.ID+"/save")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("save: status %d: %s", rec.Code, rec.Body.String())
	}
	saved := waitForSessionEnd(t, s, started.ID, "saved")
	if saved.Error != "" || saved.Map != "office-20261207-150000" || !saved.EndedAt.After(saved.StartedAt) {
		t.Errorf("saved = %+v", saved)
	}
	if _, err := os.Stat(filepath.Join(store, saved.Map, "occ_grid.yaml")); err != nil {
		t.Errorf("the saved map has no grid: %v", err)
	}
	log := waitForLog(t, saved.LogPath, "stopping")
	for _, want := range []string{"[setup] preparing environment", "session for robot:Robot env=indoor debug=False"} {
		if !strings.Contains(log, want) {
			t.Errorf("the log is missing %q:\n%s", want, log)
		}
	}

	// It stays readable as the last session, and takes no more requests.
	jsonBody(t, get(t, s, "/mapping/sessions"), &sessions)
	if len(sessions) != 1 || sessions[0].Phase != "saved" {
		t.Errorf("sessions after the end = %+v", sessions)
	}
	for _, again := range []*httptest.ResponseRecorder{
		sessionRequest(t, s, http.MethodPost, started.ID+"/save"),
		sessionRequest(t, s, http.MethodDelete, started.ID),
	} {
		if again.Code != http.StatusConflict {
			t.Errorf("a request to an ended session = %d, want 409", again.Code)
		}
	}
	if _, err := os.Stat(filepath.Join(store, saved.Map)); err != nil {
		t.Errorf("a discard after the end must leave the map alone: %v", err)
	}
}

func TestDiscardingAMappingSessionRemovesWhatItBuilt(t *testing.T) {
	for scenario, phase := range map[string]string{"normal": "mapping", "keeps-settling": "settling"} {
		t.Run(phase, func(t *testing.T) {
			s, store := newMappingServer(t, scenario)
			started := startMapSession(t, s, officeIndoor)
			view := waitForPhase(t, s, started.ID, phase)
			dir := filepath.Join(store, view.Map)
			if _, err := os.Stat(dir); err != nil {
				t.Fatalf("the session's directory: %v", err)
			}

			if rec := sessionRequest(t, s, http.MethodDelete, started.ID); rec.Code != http.StatusAccepted {
				t.Fatalf("discard: status %d: %s", rec.Code, rec.Body.String())
			}
			discarded := waitForSessionEnd(t, s, started.ID, "discarded")
			if discarded.Map != "" || discarded.Error != "" || discarded.Progress != nil {
				t.Errorf("discarded = %+v", discarded)
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Errorf("the directory should be gone, stat says %v", err)
			}
		})
	}
}

func TestAMappingSessionThatIsStartingCanOnlyBeDiscarded(t *testing.T) {
	s, store := newMappingServer(t, "never-starts")
	started := startMapSession(t, s, officeIndoor)
	waitForLog(t, started.LogPath, "session for robot:Robot")

	if rec := sessionRequest(t, s, http.MethodPost, started.ID+"/save"); rec.Code != http.StatusConflict {
		t.Errorf("save while starting = %d, want 409", rec.Code)
	}
	if rec := sessionRequest(t, s, http.MethodDelete, started.ID); rec.Code != http.StatusAccepted {
		t.Fatalf("discard: status %d: %s", rec.Code, rec.Body.String())
	}
	waitForSessionEnd(t, s, started.ID, "discarded")
	if entries, _ := os.ReadDir(store); len(entries) != 0 {
		t.Errorf("the store should be empty, has %d entries", len(entries))
	}
}

func TestAMappingSessionThatFailsSaysWhy(t *testing.T) {
	for scenario, want := range map[string]string{
		"dies":       "the mapping session exited with status 3",
		"cannot-map": "the robot's plugin cannot be mapped with",
		"no-backend": errBackendMissing.Error(),
	} {
		t.Run(scenario, func(t *testing.T) {
			s, store := newMappingServer(t, scenario)
			started := startMapSession(t, s, officeIndoor)
			failed := waitForSessionEnd(t, s, started.ID, "failed")
			if failed.Error != want {
				t.Errorf("error = %q, want %q", failed.Error, want)
			}
			// What a failed session built is left for the operator.
			if scenario == "dies" {
				if _, err := os.Stat(filepath.Join(store, failed.Map)); failed.Map == "" || err != nil {
					t.Errorf("map = %q, stat says %v", failed.Map, err)
				}
			}
		})
	}
}

func TestAMappingSessionThatSavesNoMapFails(t *testing.T) {
	s, _ := newMappingServer(t, "no-map")
	started := startMapSession(t, s, officeIndoor)
	waitForPhase(t, s, started.ID, "mapping")
	sessionRequest(t, s, http.MethodPost, started.ID+"/save")
	failed := waitForSessionEnd(t, s, started.ID, "failed")
	if failed.Error != mapping.ErrNoMapBuilt.Error() || failed.Hint != mapping.NoMapAdvice {
		t.Errorf("error = %q, hint = %q", failed.Error, failed.Hint)
	}
}

func TestTheMapBeingBuiltCannotBeDeleted(t *testing.T) {
	s, store := newMappingServer(t, "normal")
	started := startMapSession(t, s, officeIndoor)
	building := waitForPhase(t, s, started.ID, "mapping").Map

	del := func() *httptest.ResponseRecorder {
		return httpServe(t, s, httptest.NewRequest(http.MethodDelete, "/api/v1/maps/"+building, nil))
	}
	if rec := del(); rec.Code != http.StatusConflict {
		t.Fatalf("deleting the map being built = %d, want 409: %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(filepath.Join(store, building)); err != nil {
		t.Fatalf("the map being built: %v", err)
	}

	sessionRequest(t, s, http.MethodPost, started.ID+"/save")
	waitForSessionEnd(t, s, started.ID, "saved")
	if rec := del(); rec.Code != http.StatusNoContent {
		t.Errorf("deleting the saved map = %d, want 204: %s", rec.Code, rec.Body)
	}
}

func TestADebugSessionKeepsItsLogWithTheMap(t *testing.T) {
	s, store := newMappingServer(t, "normal")
	started := startMapSession(t, s, map[string]any{"name": "office", "environment": "outdoor", "debug": true})
	waitForPhase(t, s, started.ID, "mapping")
	sessionRequest(t, s, http.MethodPost, started.ID+"/save")
	saved := waitForSessionEnd(t, s, started.ID, "saved")

	kept, err := os.ReadFile(filepath.Join(store, saved.Map, mapping.DebugLog))
	if err != nil || !strings.Contains(string(kept), "session for robot:Robot env=outdoor debug=True") {
		t.Errorf("the log kept with the map: %v\n%s", err, kept)
	}
}

func TestMappingSessionStartRefusals(t *testing.T) {
	post := func(s *Server, body any) *httptest.ResponseRecorder {
		return httpServe(t, s, jsonRequest(t, http.MethodPost, "/api/v1/mapping/sessions", body))
	}
	t.Run("what the request asks for", func(t *testing.T) {
		s, _ := newMappingServer(t, "normal")
		for name, body := range map[string]any{
			"not JSON":           "office",
			"an unknown field":   map[string]any{"name": "office", "environment": "indoor", "robot": "x"},
			"no name":            map[string]any{"environment": "indoor"},
			"a name with a path": map[string]any{"name": "../office", "environment": "indoor"},
			"no environment":     map[string]any{"name": "office"},
			"an environment":     map[string]any{"name": "office", "environment": "underwater"},
			"an RMW":             map[string]any{"name": "office", "environment": "indoor", "rmw": "rmw_made_up"},
		} {
			if rec := post(s, body); rec.Code != http.StatusBadRequest {
				t.Errorf("%s = %d, want 400: %s", name, rec.Code, rec.Body.String())
			}
		}
		if s.mapSessions.active() != nil {
			t.Error("a refused request started a session")
		}
	})
	t.Run("no robot plugin", func(t *testing.T) {
		s := newTestServer(t, true)
		if rec := post(s, officeIndoor); rec.Code != http.StatusNotFound {
			t.Errorf("status = %d, want 404", rec.Code)
		}
	})
	t.Run("a robot that maps with its own software", func(t *testing.T) {
		s, _ := newMapsServer(t, vendorMappingDescribe(t.TempDir()))
		rec := post(s, officeIndoor)
		var apiErr APIError
		jsonBody(t, rec, &apiErr)
		if rec.Code != http.StatusConflict || !strings.Contains(apiErr.Message, "emos map setup") {
			t.Errorf("without its helper = %d %q, want 409 saying to set it up", rec.Code, apiErr.Message)
		}
	})
	t.Run("a robot whose plugin cannot start its software", func(t *testing.T) {
		s, _ := newMapsServer(t, `{"role": "robot", "mapping": {"kind": "vendor", "store": "/maps", "host": "local"}}`)
		if rec := post(s, officeIndoor); rec.Code != http.StatusNotImplemented {
			t.Errorf("status = %d, want 501", rec.Code)
		}
	})
	t.Run("a container install", func(t *testing.T) {
		s, _ := newMappingServer(t, "normal")
		cfg := config.LoadConfig()
		cfg.Mode = config.ModeOSSContainer
		must(t, config.SaveConfig(cfg))
		if rec := post(s, officeIndoor); rec.Code != http.StatusNotImplemented {
			t.Errorf("status = %d, want 501", rec.Code)
		}
	})
	t.Run("a recipe is running", func(t *testing.T) {
		s, _ := newMappingServer(t, "normal")
		must(t, s.runtime.TryLock(&Run{ID: "earlier", Status: RunStatusPreparing}))
		rec := post(s, officeIndoor)
		var apiErr APIError
		jsonBody(t, rec, &apiErr)
		if rec.Code != http.StatusConflict || apiErr.Code != codeAlreadyRunning {
			t.Errorf("status = %d %q, want 409 %s", rec.Code, apiErr.Code, codeAlreadyRunning)
		}
	})
	t.Run("plugins are changing", func(t *testing.T) {
		s, _ := newMappingServer(t, "normal")
		unlock, err := plugin.Lock()
		must(t, err)
		defer unlock()
		if rec := post(s, officeIndoor); rec.Code != http.StatusConflict {
			t.Errorf("status = %d, want 409", rec.Code)
		}
	})
}

func TestNothingElseStartsWhileTheRobotIsMapping(t *testing.T) {
	s, _ := newMappingServer(t, "normal")
	started := startMapSession(t, s, officeIndoor)
	defer func() {
		sessionRequest(t, s, http.MethodDelete, started.ID)
		waitForSessionEnd(t, s, started.ID, "discarded")
	}()

	rec := httpServe(t, s, jsonRequest(t, http.MethodPost, "/api/v1/mapping/sessions",
		map[string]any{"name": "second", "environment": "indoor"}))
	var apiErr APIError
	jsonBody(t, rec, &apiErr)
	if rec.Code != http.StatusConflict || apiErr.Code != codeAlreadyRunning {
		t.Errorf("a second session = %d %q, want 409 %s", rec.Code, apiErr.Code, codeAlreadyRunning)
	}

	dir := filepath.Join(config.RecipesDir, "demo")
	must(t, os.MkdirAll(dir, 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "recipe.py"), []byte("# noop"), 0o644))
	s.cfg = config.LoadConfig()
	rec = httpServe(t, s, jsonRequest(t, http.MethodPost, "/api/v1/runs", map[string]string{"recipe": "demo"}))
	if rec.Code != http.StatusConflict || s.runtime.Current() != nil {
		t.Errorf("a recipe = %d, want 409: %s", rec.Code, rec.Body.String())
	}

	claim := httptest.NewRecorder()
	if unlock, ok := s.claimPlugins(claim); ok {
		unlock()
		t.Error("a plugin change could start")
	} else if claim.Code != http.StatusConflict {
		t.Errorf("a plugin change = %d, want 409", claim.Code)
	}
	if plugin.Busy() {
		t.Error("a refused plugin change kept the plugin lock")
	}
}

// sseEvent is one event of a recorded stream.
type sseEvent struct {
	name string
	view MapSessionView
}

func sessionEvents(t *testing.T, body string) []sseEvent {
	t.Helper()
	var events []sseEvent
	for _, block := range strings.Split(body, "\n\n") {
		var event sseEvent
		for _, line := range strings.Split(block, "\n") {
			if name, ok := strings.CutPrefix(line, "event: "); ok {
				event.name = name
			}
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				if err := json.Unmarshal([]byte(data), &event.view); err != nil {
					t.Fatalf("event data %q: %v", data, err)
				}
			}
		}
		if event.name != "" {
			events = append(events, event)
		}
	}
	return events
}

func TestTheEventStreamFollowsTheSessionToItsEnd(t *testing.T) {
	s, _ := newMappingServer(t, "normal")
	started := startMapSession(t, s, officeIndoor)
	path := "/api/v1/mapping/sessions/" + started.ID + "/events"

	ticket, _, err := s.sseTickets.Issue("")
	must(t, err)
	rec := httptest.NewRecorder()
	streamed := make(chan struct{})
	go func() {
		defer close(streamed)
		s.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path+"?ticket="+ticket, nil))
	}()

	waitForPhase(t, s, started.ID, "mapping")
	sessionRequest(t, s, http.MethodPost, started.ID+"/save")
	select {
	case <-streamed:
	case <-time.After(20 * time.Second):
		t.Fatal("the stream did not end with the session")
	}

	if got := rec.Header().Get("Content-Type"); got != "text/event-stream" {
		t.Errorf("Content-Type = %q", got)
	}
	events := sessionEvents(t, rec.Body.String())
	if len(events) < 3 {
		t.Fatalf("events = %+v", events)
	}
	var phases []string
	for i, event := range events[:len(events)-1] {
		if event.name != "session" || event.view.ID != started.ID || event.view.EndedAt != nil {
			t.Errorf("event %d = %+v", i, event)
		}
		if len(phases) == 0 || phases[len(phases)-1] != event.view.Phase {
			phases = append(phases, event.view.Phase)
		}
	}
	// Whatever it saw of the start, it saw the session mapping, then saving.
	if n := len(phases); n < 2 || phases[n-2] != "mapping" || phases[n-1] != "saving" {
		t.Errorf("phases = %q", phases)
	}
	if last := events[len(events)-1]; last.name != "end" || last.view.Phase != "saved" || last.view.EndedAt == nil {
		t.Errorf("the last event = %+v", last)
	}

	// A stream opened on an ended session says how it ended, and closes.
	waitForSessionEnd(t, s, started.ID, "saved")
	ticket, _, err = s.sseTickets.Issue("")
	must(t, err)
	rec = httpServe(t, s, httptest.NewRequest(http.MethodGet, path+"?ticket="+ticket, nil))
	if events := sessionEvents(t, rec.Body.String()); len(events) != 1 || events[0].name != "end" {
		t.Errorf("events of an ended session = %+v", events)
	}
}

func TestTheEventStreamSaysWhenThePictureChanges(t *testing.T) {
	orig := mapProgressInterval
	mapProgressInterval = 20 * time.Millisecond
	t.Cleanup(func() { mapProgressInterval = orig })

	s, store := newMappingServer(t, "normal")
	started := startMapSession(t, s, officeIndoor)
	view := waitForPhase(t, s, started.ID, "mapping")
	defer func() {
		sessionRequest(t, s, http.MethodDelete, started.ID)
		waitForSessionEnd(t, s, started.ID, "discarded")
	}()

	ticket, _, err := s.sseTickets.Issue("")
	must(t, err)
	ctx, hangUp := context.WithCancel(context.Background())
	rec := httptest.NewRecorder()
	streamed := make(chan struct{})
	go func() {
		defer close(streamed)
		req := httptest.NewRequest(http.MethodGet,
			"/api/v1/mapping/sessions/"+started.ID+"/events?ticket="+ticket, nil)
		s.router.ServeHTTP(rec, req.WithContext(ctx))
	}()

	// The session redraws the picture; nothing else about it changes.
	time.Sleep(100 * time.Millisecond)
	must(t, os.WriteFile(filepath.Join(store, view.Map, mapping.StateFile), []byte(`{"points": 60000}`), 0o644))
	time.Sleep(300 * time.Millisecond)
	hangUp()
	<-streamed

	events := sessionEvents(t, rec.Body.String())
	if len(events) != 2 {
		t.Fatalf("want the session as it was and one change, got:\n%s", rec.Body.String())
	}
	if first, second := events[0].view.Progress, events[1].view.Progress; first == nil || second == nil ||
		first.Points != 48211 || second.Points != 60000 {
		t.Errorf("progress = %+v then %+v", first, second)
	}
}

func TestMappingSessionsNeedTheTokenAndTheirStreamATicket(t *testing.T) {
	s := newTestServer(t, false)
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"list":    get(t, s, "/mapping/sessions"),
		"start":   httpServe(t, s, jsonRequest(t, http.MethodPost, "/api/v1/mapping/sessions", officeIndoor)),
		"get":     sessionRequest(t, s, http.MethodGet, "nope"),
		"save":    sessionRequest(t, s, http.MethodPost, "nope/save"),
		"discard": sessionRequest(t, s, http.MethodDelete, "nope"),
		"events":  sessionRequest(t, s, http.MethodGet, "nope/events"),
	} {
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without credentials = %d, want 401", name, rec.Code)
		}
	}
	// The browser's EventSource cannot send the token, so the stream takes a
	// single-use ticket in its place.
	ticket, _, err := s.sseTickets.Issue("")
	must(t, err)
	if rec := sessionRequest(t, s, http.MethodGet, "nope/events?ticket="+ticket); rec.Code != http.StatusNotFound {
		t.Errorf("a stream with a ticket = %d, want it past the gate to 404", rec.Code)
	}
}

func TestAnUnknownMappingSessionIsNotFound(t *testing.T) {
	s, _ := newMappingServer(t, "normal")
	ticket, _, err := s.sseTickets.Issue("")
	must(t, err)
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"get":     sessionRequest(t, s, http.MethodGet, "nope"),
		"save":    sessionRequest(t, s, http.MethodPost, "nope/save"),
		"discard": sessionRequest(t, s, http.MethodDelete, "nope"),
		"events":  sessionRequest(t, s, http.MethodGet, "nope/events?ticket="+ticket),
	} {
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", name, rec.Code)
		}
	}
	rec := get(t, s, "/mapping/sessions")
	if got := rec.Body.String(); rec.Code != http.StatusOK || got != "[]\n" {
		t.Errorf("no sessions = %d %q, want an empty list", rec.Code, got)
	}
}

func TestShutdownSavesTheMapBeingBuilt(t *testing.T) {
	s, store := newMappingServer(t, "normal")
	started := startMapSession(t, s, officeIndoor)
	view := waitForPhase(t, s, started.ID, "mapping")

	s.drainRuns(20 * time.Second)

	if got := mapSession(t, s, started.ID); got.Phase != "saved" {
		t.Errorf("the session ended %s (%s), want saved", got.Phase, got.Error)
	}
	if _, err := os.Stat(filepath.Join(store, view.Map, "occ_grid.yaml")); err != nil {
		t.Errorf("the map was not saved: %v", err)
	}
	if s.mapSessions.active() != nil {
		t.Error("the session still holds the robot")
	}
}

func TestShutdownEndsASessionThatWillNotStop(t *testing.T) {
	orig := mapStopGrace
	mapStopGrace = 200 * time.Millisecond
	t.Cleanup(func() { mapStopGrace = orig })

	s, _ := newMappingServer(t, "will-not-stop")
	started := startMapSession(t, s, officeIndoor)
	waitForPhase(t, s, started.ID, "mapping")

	s.drainRuns(20 * time.Second)

	got := mapSession(t, s, started.ID)
	if got.Phase != "failed" || got.Error != mapping.ErrStopInterrupted.Error() {
		t.Errorf("the session ended %s (%s)", got.Phase, got.Error)
	}
	if s.mapSessions.active() != nil {
		t.Error("the session still holds the robot")
	}
}

func TestShutdownStopsASessionThatIsStillStarting(t *testing.T) {
	s, _ := newMappingServer(t, "never-starts")
	started := startMapSession(t, s, officeIndoor)
	waitForLog(t, started.LogPath, "session for robot:Robot")

	s.drainRuns(20 * time.Second)

	if got := mapSession(t, s, started.ID); got.Phase != "failed" || got.EndedAt == nil {
		t.Errorf("the session ended %s (%s)", got.Phase, got.Error)
	}
}

// newVendorMappingServer returns a test server on a robot that maps with its
// own software, its helper installed, the robot's map store, and what its
// tool was run with so far. Its start command leaves the active map alone.
func newVendorMappingServer(t *testing.T) (*Server, string, func() string) {
	t.Helper()
	store := t.TempDir()
	s, _ := newMapsServer(t, strings.Replace(vendorMappingDescribe(store), `"start": ["sudo", "drmap", "mapping",`,
		`"environments": {"indoor": ["-i"], "outdoor": ["-o"]}, "start": ["sudo", "drmap", "mapping", "-b",`, 1))
	calls := vendorTool(t, store)
	installMapHelper(t)
	return s, store, func() string {
		data, _ := os.ReadFile(calls)
		return string(data)
	}
}

func TestAVendorMappingSessionGoesFromStartToASavedMap(t *testing.T) {
	s, store, ran := newVendorMappingServer(t)
	addMap(t, store, "site-a", true)
	must(t, os.Symlink("site-a", filepath.Join(store, "active")))

	started := startMapSession(t, s, map[string]any{"name": "yard", "environment": "outdoor", "debug": true})
	if started.Phase != "starting" || started.Environment != "outdoor" || started.Debug {
		t.Errorf("started = %+v", started)
	}
	view := waitForPhase(t, s, started.ID, "mapping")
	if view.Map != "yard-20261215-120000" || view.Progress != nil || len(view.Warnings) != 0 {
		t.Errorf("mapping = %+v", view)
	}

	// The map being built is the session's to remove, and the robot must not
	// start localizing on another one.
	for _, req := range []struct{ method, path string }{
		{http.MethodDelete, "/maps/" + view.Map}, {http.MethodPost, "/maps/site-a/use"},
		{http.MethodPost, "/mapping/sessions"},
	} {
		body := []byte(nil)
		if req.path == "/mapping/sessions" {
			body = []byte(`{"name": "second", "environment": "indoor"}`)
		}
		if rec := send(t, s, req.method, req.path, body); rec.Code != http.StatusConflict {
			t.Errorf("%s %s while mapping = %d, want 409: %s", req.method, req.path, rec.Code, rec.Body.String())
		}
	}

	if rec := sessionRequest(t, s, http.MethodPost, started.ID+"/save"); rec.Code != http.StatusAccepted {
		t.Fatalf("save = %d: %s", rec.Code, rec.Body.String())
	}
	view = waitForSessionEnd(t, s, started.ID, "saved")
	if view.Map != "yard-20261215-120000" || view.Error != "" || len(view.Warnings) != 0 {
		t.Errorf("saved = %+v", view)
	}
	if want := "mapping -b -n yard -o\nstop_mapping\n"; ran() != want {
		t.Errorf("the tool was run with %q, want %q", ran(), want)
	}
	if target, _ := os.Readlink(filepath.Join(store, "active")); target != "site-a" {
		t.Errorf("the active map is %q, want site-a", target)
	}
	if log, _ := os.ReadFile(view.LogPath); !strings.Contains(string(log), "preparing yard\n") {
		t.Errorf("the tool's output is not in the session's log:\n%s", log)
	}
}

func TestDiscardingAVendorMappingSessionStopsItAndRemovesItsMap(t *testing.T) {
	for name, phase := range map[string]string{"yard": "mapping", "slow": "starting"} {
		t.Run("while "+phase, func(t *testing.T) {
			s, store, ran := newVendorMappingServer(t)
			started := startMapSession(t, s, map[string]any{"name": name, "environment": "indoor"})
			if phase == "starting" {
				waitForLog(t, started.LogPath, "preparing slow")
			}
			waitForPhase(t, s, started.ID, phase)
			if rec := sessionRequest(t, s, http.MethodDelete, started.ID); rec.Code != http.StatusAccepted {
				t.Fatalf("discard = %d: %s", rec.Code, rec.Body.String())
			}
			view := waitForSessionEnd(t, s, started.ID, "discarded")
			if view.Map != "" || view.Error != "" {
				t.Errorf("discarded = %+v", view)
			}
			if left, _ := os.ReadDir(store); len(left) != 0 {
				t.Errorf("the store still holds %v", left)
			}
			if !strings.HasSuffix(ran(), "stop_mapping\n") {
				t.Errorf("the tool was run with %q, want it stopped", ran())
			}
		})
	}
}

func TestAVendorSessionThatMadeItsMapActiveCannotRemoveIt(t *testing.T) {
	// A tool that makes a map active as it starts to build it.
	store := t.TempDir()
	s, _ := newMapsServer(t, vendorMappingDescribe(store))
	vendorTool(t, store)
	installMapHelper(t)

	// Its plugin declares no environments, so what the page sent is dropped.
	started := startMapSession(t, s, officeIndoor)
	if started.Environment != "" {
		t.Errorf("environment = %q on a robot without the setting", started.Environment)
	}
	waitForPhase(t, s, started.ID, "mapping")
	sessionRequest(t, s, http.MethodDelete, started.ID)
	view := waitForSessionEnd(t, s, started.ID, "discarded")
	if view.Map != "office-20261215-120000" || !strings.Contains(view.Error, "is the active map") {
		t.Errorf("discarded = %+v", view)
	}
}

func TestAVendorMappingSessionSaysWhatWentWrong(t *testing.T) {
	t.Run("the start command", func(t *testing.T) {
		s, _, ran := newVendorMappingServer(t)
		started := startMapSession(t, s, map[string]any{"name": "no-lidar", "environment": "indoor"})
		view := waitForSessionEnd(t, s, started.ID, "failed")
		if !strings.HasPrefix(view.Error, "start mapping: ") || !strings.HasSuffix(view.Error, "drmap: the LiDAR is silent") {
			t.Errorf("error = %q", view.Error)
		}
		if strings.Contains(ran(), "stop_mapping") {
			t.Error("a start that failed was stopped")
		}
	})
	t.Run("the stop command", func(t *testing.T) {
		s, _, _ := newVendorMappingServer(t)
		started := startMapSession(t, s, map[string]any{"name": "unstopped", "environment": "indoor"})
		waitForPhase(t, s, started.ID, "mapping")
		sessionRequest(t, s, http.MethodPost, started.ID+"/save")
		view := waitForSessionEnd(t, s, started.ID, "failed")
		if !strings.HasSuffix(view.Error, "drmap: the mapper did not answer") ||
			len(view.Warnings) != 1 || !strings.Contains(view.Warnings[0], "may still be mapping") {
			t.Errorf("failed = %q, warnings %q", view.Error, view.Warnings)
		}
	})
	t.Run("the stop command of a discarded session", func(t *testing.T) {
		s, _, _ := newVendorMappingServer(t)
		started := startMapSession(t, s, map[string]any{"name": "unstopped", "environment": "indoor"})
		waitForPhase(t, s, started.ID, "mapping")
		sessionRequest(t, s, http.MethodDelete, started.ID)
		view := waitForSessionEnd(t, s, started.ID, "discarded")
		if !strings.HasPrefix(view.Error, "stop mapping: ") || len(view.Warnings) != 1 {
			t.Errorf("discarded = %q, warnings %q", view.Error, view.Warnings)
		}
	})
	t.Run("a map without a grid", func(t *testing.T) {
		s, _, _ := newVendorMappingServer(t)
		started := startMapSession(t, s, map[string]any{"name": "no-grid", "environment": "indoor"})
		waitForPhase(t, s, started.ID, "mapping")
		sessionRequest(t, s, http.MethodPost, started.ID+"/save")
		view := waitForSessionEnd(t, s, started.ID, "saved")
		if len(view.Warnings) != 1 || !strings.Contains(view.Warnings[0], "no occupancy grid") {
			t.Errorf("warnings = %q", view.Warnings)
		}
	})
}

func TestShutdownStopsAVendorsSoftware(t *testing.T) {
	for name, phase := range map[string]string{"yard": "mapping", "slow": "starting"} {
		t.Run("while "+phase, func(t *testing.T) {
			s, store, ran := newVendorMappingServer(t)
			started := startMapSession(t, s, map[string]any{"name": name, "environment": "indoor"})
			if phase == "starting" {
				waitForLog(t, started.LogPath, "preparing slow")
			}
			waitForPhase(t, s, started.ID, phase)

			s.drainRuns(20 * time.Second)

			if got := mapSession(t, s, started.ID); got.Phase != "saved" {
				t.Errorf("the session ended %s (%s), want saved", got.Phase, got.Error)
			}
			if !strings.HasSuffix(ran(), "stop_mapping\n") {
				t.Errorf("the tool was run with %q, want it stopped", ran())
			}
			if _, err := os.Stat(filepath.Join(store, name+"-20261215-120000", "occ_grid.yaml")); err != nil {
				t.Errorf("the map was not saved: %v", err)
			}
		})
	}
}
