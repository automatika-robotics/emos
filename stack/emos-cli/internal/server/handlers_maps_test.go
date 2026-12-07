package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/automatika-robotics/emos-cli/internal/config"
)

const nativeMappingDescribe = `{"role": "robot", "mapping": {"kind": "native", "cloud": "lidar",
	"store": "~/emos/maps", "active_link": "active"}}`

// A vendor store somewhere this user can read, as the M20's is.
func vendorMappingDescribe(store string) string {
	return `{"role": "robot", "mapping": {"kind": "vendor",
		"start": ["sudo", "drmap", "mapping", "-n", "{name}"], "stop": ["sudo", "drmap", "stop_mapping"],
		"apply": ["sudo", "drmap", "apply", "{path}"], "store": "` + store + `", "grid": "occ_grid.yaml",
		"active_link": "active", "requires_root": true, "host": "local"}}`
}

// newMapsServer returns a test server whose robot plugin declares mapping as
// describe says, and the native map store's directory.
func newMapsServer(t *testing.T, describe string) (*Server, string) {
	t.Helper()
	s := newTestServer(t, true)
	origArchives := config.MapArchivesDir
	config.MapArchivesDir = filepath.Join(config.HomeDir, "emos", "map-archives")
	t.Cleanup(func() { config.MapArchivesDir = origArchives })
	savePlugins(t, &config.PluginInfo{Slug: "robot_plugin", EntryPoint: "robot:Robot",
		Role: config.RoleRobot, Describe: json.RawMessage(describe)})
	return s, filepath.Join(config.HomeDir, "emos", "maps")
}

// addMap puts a map into store: a 2x1 grid of one free and one occupied cell
// when withGrid, else only what an unfinished session leaves.
func addMap(t *testing.T, store, name string, withGrid bool) string {
	t.Helper()
	dir := filepath.Join(store, name)
	if err := os.MkdirAll(filepath.Join(dir, "glim"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(file, content string) {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("glim/working.bin", "working data")
	if withGrid {
		write("occ_grid.yaml", "image: occ_grid.pgm\nresolution: 0.05\norigin: [0.0, 0.0, 0.0]\n"+
			"negate: 0\noccupied_thresh: 0.65\nfree_thresh: 0.196\n")
		write("occ_grid.pgm", "P5\n2 1\n255\n\xfe\x00")
		write("full_cloud.pcd", "points")
		write("map.json", `{"created_at": "2026-12-07T10:00:00+01:00", "duration_s": 61.5, "points": 6,
			"robot": {"name": "Lite3"}, "backend": {"name": "glim", "environment": "indoor"}}`)
	}
	return dir
}

func get(t *testing.T, s *Server, path string) *httptest.ResponseRecorder {
	t.Helper()
	return httpServe(t, s, httptest.NewRequest(http.MethodGet, "/api/v1"+path, nil))
}

func send(t *testing.T, s *Server, method, path string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	return httpServe(t, s, httptest.NewRequest(method, "/api/v1"+path, bytes.NewReader(body)))
}

func listMaps(t *testing.T, s *Server) MapsView {
	t.Helper()
	rec := get(t, s, "/maps")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /maps = %d: %s", rec.Code, rec.Body.String())
	}
	var view MapsView
	jsonBody(t, rec, &view)
	return view
}

func TestMapsWithoutARobotOrMappingSupport(t *testing.T) {
	s := newTestServer(t, true)
	// Why there is no store is the answer's message, which the page shows.
	why := func(path string) string {
		t.Helper()
		rec := get(t, s, path)
		var apiErr APIError
		jsonBody(t, rec, &apiErr)
		if rec.Code != http.StatusNotFound || apiErr.Code != codeNotFound {
			t.Fatalf("GET %s = %d %q, want 404 not_found", path, rec.Code, apiErr.Code)
		}
		return apiErr.Message
	}
	if msg := why("/maps"); !strings.Contains(msg, "No robot plugin is installed") {
		t.Errorf("no plugin: %q", msg)
	}
	savePlugins(t, &config.PluginInfo{Slug: "p", EntryPoint: "p:P", Describe: json.RawMessage(`{"role": "robot"}`)})
	for _, path := range []string{"/maps", "/maps/office", "/maps/office/image"} {
		if msg := why(path); !strings.Contains(msg, "declares no mapping support") {
			t.Errorf("%s with no mapping declared: %q", path, msg)
		}
	}
}

func TestAStoreThatCannotBeReadIsSaidSo(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads every store")
	}
	s, store := newMapsServer(t, nativeMappingDescribe)
	addMap(t, store, "office", true)
	if err := os.Chmod(store, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(store, 0o755) })
	rec := get(t, s, "/maps")
	var apiErr APIError
	jsonBody(t, rec, &apiErr)
	if rec.Code != http.StatusForbidden || !strings.Contains(apiErr.Message, store) {
		t.Errorf("an unreadable store = %d %q, want 403 naming it", rec.Code, apiErr.Message)
	}
}

func TestMapsListsTheStoreNewestFirst(t *testing.T) {
	s, store := newMapsServer(t, nativeMappingDescribe)
	// An empty store lists as an empty array, never null.
	if rec := get(t, s, "/maps"); rec.Body.String() != `{"manage":true,"maps":[]}`+"\n" {
		t.Fatalf("an empty store: %s", rec.Body.String())
	}

	older := addMap(t, store, "office", true)
	addMap(t, store, "yard", false)
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(older, past, past); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("office", filepath.Join(store, "active")); err != nil {
		t.Fatal(err)
	}

	view := listMaps(t, s)
	if !view.Manage || len(view.Maps) != 2 {
		t.Fatalf("view = %+v", view)
	}
	yard, office := view.Maps[0], view.Maps[1]
	if yard.Name != "yard" || yard.HasGrid || yard.Grid != nil || yard.Active {
		t.Errorf("the unfinished map = %+v", yard)
	}
	if office.Name != "office" || !office.Active || !office.HasGrid || office.Grid == nil {
		t.Fatalf("the finished map = %+v", office)
	}
	if *office.Grid != (GridView{Resolution: 0.05, Width: 2, Height: 1}) {
		t.Errorf("its grid = %+v", *office.Grid)
	}
}

func TestMapDetailCarriesTheSessionsRecord(t *testing.T) {
	s, store := newMapsServer(t, nativeMappingDescribe)
	dir := addMap(t, store, "office", true)
	rec := get(t, s, "/maps/office")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var detail MapDetail
	jsonBody(t, rec, &detail)
	if detail.Path != dir || detail.Robot != "Lite3" || detail.Environment != "indoor" ||
		detail.DurationS != 61.5 || detail.Points != 6 || detail.CreatedAt == "" {
		t.Errorf("detail = %+v", detail)
	}
	if detail.ArchiveBytes == 0 {
		t.Error("no download size for a map EMOS built")
	}
	if rec := get(t, s, "/maps/nowhere"); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown map = %d, want 404", rec.Code)
	}
	// A name is matched against the store's entries, never joined to a path.
	if rec := get(t, s, "/maps/..%2F..%2Fetc"); rec.Code != http.StatusNotFound {
		t.Errorf("a path as a name = %d, want 404", rec.Code)
	}
}

func TestMapImageIsTheGridOrTheSessionsPreview(t *testing.T) {
	s, store := newMapsServer(t, nativeMappingDescribe)
	addMap(t, store, "office", true)
	rec := get(t, s, "/maps/office/image")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("status = %d, type = %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	img, err := png.Decode(rec.Body)
	if err != nil {
		t.Fatalf("the picture is not a PNG: %v", err)
	}
	if b := img.Bounds(); b.Dx() != 2 || b.Dy() != 1 {
		t.Errorf("the picture is %dx%d, want the grid's 2x1", b.Dx(), b.Dy())
	}
	free, _, _, _ := img.At(0, 0).RGBA()
	occupied, _, _, _ := img.At(1, 0).RGBA()
	if free>>8 != 245 || occupied>>8 != 30 {
		t.Errorf("free = %d, occupied = %d; want the preview's 245 and 30", free>>8, occupied>>8)
	}

	// Unchanged since the browser last asked.
	again := httptest.NewRequest(http.MethodGet, "/api/v1/maps/office/image", nil)
	again.Header.Set("If-Modified-Since", rec.Header().Get("Last-Modified"))
	if rec := httpServe(t, s, again); rec.Code != http.StatusNotModified {
		t.Errorf("an unchanged picture = %d, want 304", rec.Code)
	}

	dir := addMap(t, store, "yard", false)
	if rec := get(t, s, "/maps/yard/image"); rec.Code != http.StatusNotFound {
		t.Errorf("a map with nothing to show = %d, want 404", rec.Code)
	}
	if err := os.WriteFile(filepath.Join(dir, "preview.png"), []byte("\x89PNG\r\n\x1a\npreview"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rec := get(t, s, "/maps/yard/image"); rec.Code != http.StatusOK || !strings.HasSuffix(rec.Body.String(), "preview") {
		t.Errorf("a session's preview = %d %q", rec.Code, rec.Body.String())
	}
}

func TestMapUseAndDelete(t *testing.T) {
	s, store := newMapsServer(t, nativeMappingDescribe)
	addMap(t, store, "office", true)
	addMap(t, store, "lab", true)
	addMap(t, store, "yard", false)

	if rec := send(t, s, http.MethodPost, "/maps/office/use", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("use = %d: %s", rec.Code, rec.Body.String())
	}
	if target, err := os.Readlink(filepath.Join(store, "active")); err != nil || target != "office" {
		t.Fatalf("active link -> %q (%v), want office", target, err)
	}
	if rec := send(t, s, http.MethodPost, "/maps/yard/use", nil); rec.Code != http.StatusConflict {
		t.Errorf("using a map without a grid = %d, want 409", rec.Code)
	}

	if rec := send(t, s, http.MethodDelete, "/maps/office", nil); rec.Code != http.StatusConflict {
		t.Errorf("deleting the active map = %d, want 409", rec.Code)
	}
	if rec := send(t, s, http.MethodDelete, "/maps/lab", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(store, "lab")); !os.IsNotExist(err) {
		t.Error("the deleted map is still in the store")
	}
	if _, err := os.Stat(filepath.Join(store, "office")); err != nil {
		t.Error("the active map went with it")
	}
}

func TestMapArchiveAndImportRoundTrip(t *testing.T) {
	s, store := newMapsServer(t, nativeMappingDescribe)
	addMap(t, store, "office", true)

	rec := get(t, s, "/maps/office/archive")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("status = %d, type = %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if got := rec.Header().Get("Content-Disposition"); got != "attachment; filename=office.zip" {
		t.Errorf("Content-Disposition = %q", got)
	}
	archive := rec.Body.Bytes()
	r, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatalf("the download is not a zip: %v", err)
	}
	packed := map[string]bool{}
	for _, f := range r.File {
		packed[f.Name] = true
	}
	if !packed["office/occ_grid.yaml"] || !packed["office/occ_grid.pgm"] || !packed["office/full_cloud.pcd"] {
		t.Errorf("the download packs %v", packed)
	}
	if packed["office/glim/working.bin"] {
		t.Error("the backend's working data was packed")
	}

	// The store already has this map.
	if rec := send(t, s, http.MethodPost, "/maps/import", archive); rec.Code != http.StatusConflict {
		t.Errorf("importing over a map = %d, want 409", rec.Code)
	}
	if err := os.RemoveAll(filepath.Join(store, "office")); err != nil {
		t.Fatal(err)
	}
	rec = send(t, s, http.MethodPost, "/maps/import", archive)
	if rec.Code != http.StatusCreated {
		t.Fatalf("import = %d: %s", rec.Code, rec.Body.String())
	}
	var imported MapView
	jsonBody(t, rec, &imported)
	if imported.Name != "office" || !imported.HasGrid || imported.Grid == nil || imported.Grid.Width != 2 {
		t.Errorf("imported = %+v", imported)
	}
	if _, err := os.Stat(filepath.Join(store, "office", "full_cloud.pcd")); err != nil {
		t.Error("the imported map is missing its cloud")
	}

	rec = send(t, s, http.MethodPost, "/maps/import", []byte("not a zip"))
	if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), ".upload-") {
		t.Errorf("a file that is no archive = %d: %s", rec.Code, rec.Body.String())
	}
	leftovers, _ := filepath.Glob(filepath.Join(config.MapArchivesDir, ".upload-*"))
	if len(leftovers) != 0 {
		t.Errorf("uploads left behind: %v", leftovers)
	}
}

func TestAMapDownloadNeedsATicket(t *testing.T) {
	// The browser saves the download itself, so the request carries a
	// single-use ticket in place of the token.
	s := newTestServer(t, false)
	savePlugins(t, &config.PluginInfo{Slug: "robot_plugin", EntryPoint: "robot:Robot",
		Role: config.RoleRobot, Describe: json.RawMessage(nativeMappingDescribe)})
	addMap(t, filepath.Join(config.HomeDir, "emos", "maps"), "office", true)

	if rec := get(t, s, "/maps/office/archive"); rec.Code != http.StatusUnauthorized {
		t.Errorf("a download without a ticket = %d, want 401", rec.Code)
	}
	ticket, _, err := s.sseTickets.Issue()
	if err != nil {
		t.Fatal(err)
	}
	if rec := get(t, s, "/maps/office/archive?ticket="+ticket); rec.Code != http.StatusOK {
		t.Fatalf("a download with a ticket = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := get(t, s, "/maps/office/archive?ticket="+ticket); rec.Code != http.StatusUnauthorized {
		t.Errorf("a ticket used twice = %d, want 401", rec.Code)
	}
	// Everything else about a map needs the token.
	if rec := get(t, s, "/maps"); rec.Code != http.StatusUnauthorized {
		t.Errorf("the list without a token = %d, want 401", rec.Code)
	}
}

func TestAVendorStoreIsShownButNotChanged(t *testing.T) {
	store := t.TempDir()
	s, _ := newMapsServer(t, vendorMappingDescribe(store))
	addMap(t, store, "site-20261207-100000", true)

	view := listMaps(t, s)
	if view.Manage || len(view.Maps) != 1 || !view.Maps[0].HasGrid {
		t.Fatalf("view = %+v", view)
	}
	if rec := get(t, s, "/maps/site-20261207-100000/image"); rec.Code != http.StatusOK {
		t.Errorf("a vendor map's picture = %d", rec.Code)
	}
	for _, req := range []struct{ method, path string }{
		{http.MethodPost, "/maps/site-20261207-100000/use"},
		{http.MethodDelete, "/maps/site-20261207-100000"},
		{http.MethodGet, "/maps/site-20261207-100000/archive"},
		{http.MethodPost, "/maps/import"},
	} {
		rec := send(t, s, req.method, req.path, nil)
		var apiErr APIError
		jsonBody(t, rec, &apiErr)
		if rec.Code != http.StatusNotImplemented || apiErr.Code != codeUnsupported {
			t.Errorf("%s %s = %d %q, want 501 unsupported", req.method, req.path, rec.Code, apiErr.Code)
		}
	}
	if _, err := os.Stat(filepath.Join(store, "site-20261207-100000")); err != nil {
		t.Error("the vendor's map was touched")
	}
}

func TestMapTransfersAreNotTimed(t *testing.T) {
	for path, want := range map[string]bool{
		"/api/v1/maps/office/archive": true,
		"/api/v1/maps/import":         true,
		"/api/v1/maps":                false,
		"/api/v1/maps/office":         false,
		"/api/v1/maps/office/image":   false,
		"/api/v1/runs/abc/archive":    false,
	} {
		if got := isMapTransfer(httptest.NewRequest(http.MethodGet, path, nil)); got != want {
			t.Errorf("isMapTransfer(%s) = %v, want %v", path, got, want)
		}
	}

	// A handler slower than the limit is cut off unless its request is exempt.
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			w.WriteHeader(http.StatusGatewayTimeout)
		case <-time.After(50 * time.Millisecond):
			w.WriteHeader(http.StatusOK)
		}
	})
	timed := requestTimeout(5*time.Millisecond, isMapTransfer)(slow)
	for path, want := range map[string]int{
		"/api/v1/maps/office/archive": http.StatusOK,
		"/api/v1/maps":                http.StatusGatewayTimeout,
	} {
		rec := httptest.NewRecorder()
		timed.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != want {
			t.Errorf("%s = %d, want %d", path, rec.Code, want)
		}
	}
}
