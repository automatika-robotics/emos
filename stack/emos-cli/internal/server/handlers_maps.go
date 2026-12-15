package server

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/automatika-robotics/emos-cli/internal/config"
	"github.com/automatika-robotics/emos-cli/internal/mapping"
)

// maxMapUpload bounds an uploaded map archive by size.
const maxMapUpload = 2 << 30

// MapsView is the wire shape for /maps. The maps in this robot's store, newest
// first.
type MapsView struct {
	// Kind says who builds this robot's maps. Native for EMOS, vendor for the
	// robot's own software.
	Kind mapping.Kind `json:"kind"`
	// Manage says the maps can be changed from here: made active, deleted,
	// imported and downloaded.
	Manage bool `json:"manage"`
	// Hint is what to do on the robot so that they can be. Empty when Manage.
	Hint string `json:"hint,omitempty"`
	// Environments are the places a new map can be made in. Left out when the
	// robot's mapping has no such setting.
	Environments []string `json:"environments,omitempty"`
	// AreaLimitM is the side in metres of the largest area the robot's own
	// software maps. Left out when the plugin declares none.
	AreaLimitM float64   `json:"area_limit_m,omitempty"`
	Maps       []MapView `json:"maps"`
}

// MapView is one map in /maps.
type MapView struct {
	Name     string    `json:"name"`
	Active   bool      `json:"active"`
	Modified time.Time `json:"modified"`
	// HasGrid is false for a map a recipe cannot load.
	HasGrid bool      `json:"has_grid"`
	Grid    *GridView `json:"grid,omitempty"`
}

// GridView is a map's occupancy grid: its cell size in metres and its size in
// cells.
type GridView struct {
	Resolution float64 `json:"resolution"`
	Width      int     `json:"width"`
	Height     int     `json:"height"`
}

// MapDetail is the wire shape for /maps/{name}.
type MapDetail struct {
	MapView
	Path string `json:"path"`
	// What the session recorded, for a map EMOS built itself.
	CreatedAt   string  `json:"created_at,omitempty"`
	DurationS   float64 `json:"duration_s,omitempty"`
	Points      int     `json:"points,omitempty"`
	Environment string  `json:"environment,omitempty"`
	Robot       string  `json:"robot,omitempty"`
	// ArchiveBytes is the size of the files a download packs.
	ArchiveBytes int64 `json:"archive_bytes,omitempty"`
}

func mapView(m *mapping.Map) MapView {
	view := MapView{Name: m.Name, Active: m.Active, Modified: m.Modified, HasGrid: m.Grid != ""}
	if m.Grid != "" {
		if grid, err := mapping.ReadGrid(m.Grid); err == nil {
			view.Grid = &GridView{Resolution: grid.Resolution, Width: grid.Width, Height: grid.Height}
		}
	}
	return view
}

// manageHint is what has to be done on the robot before its maps can be
// changed from here.
func manageHint(decl *mapping.Declaration) string {
	switch decl.HelperState() {
	case mapping.HelperNotInstalled:
		return "Run 'emos map setup' in a terminal on the robot. After that its maps can be changed from here."
	case mapping.HelperOutOfDate:
		return "This robot's plugin has changed how it maps. " +
			"Run 'emos map setup' in a terminal on the robot again to change its maps from here."
	}
	return ""
}

func (s *Server) handleMapsList(w http.ResponseWriter, r *http.Request) {
	decl, ok := s.mapStore(w)
	if !ok {
		return
	}
	maps, err := decl.List()
	if err != nil {
		writeMapErr(w, err)
		return
	}
	hint := manageHint(decl)
	view := MapsView{
		Kind: decl.Kind, Manage: hint == "", Hint: hint,
		Environments: decl.EnvironmentChoices(), Maps: make([]MapView, 0, len(maps)),
	}
	if decl.Kind == mapping.KindVendor {
		view.AreaLimitM = decl.Vendor.AreaLimitM
	}
	for i := len(maps) - 1; i >= 0; i-- {
		view.Maps = append(view.Maps, mapView(&maps[i]))
	}
	writeJSON(w, http.StatusOK, view)
}

// mapStore resolves the installed robot's map store, answering the request
// itself when there is none. The answer says why, for the page to show.
func (s *Server) mapStore(w http.ResponseWriter) (*mapping.Declaration, bool) {
	return mapStoreOf(w, config.LoadConfig())
}

// mapStoreOf is mapStore for a config already loaded.
func mapStoreOf(w http.ResponseWriter, cfg *config.EMOSConfig) (*mapping.Declaration, bool) {
	decl, err := mapping.Resolve(cfg)
	switch {
	case errors.Is(err, mapping.ErrNoPlugin):
		writeErr(w, http.StatusNotFound, codeNotFound,
			"No robot plugin is installed, so there is no robot to map with.")
		return nil, false
	case errors.Is(err, mapping.ErrNotSupported):
		writeErr(w, http.StatusNotFound, codeNotFound, "This robot's plugin declares no mapping support.")
		return nil, false
	case err != nil:
		writeErr(w, http.StatusInternalServerError, codeInternal, err.Error())
		return nil, false
	}
	return decl, true
}

// findMap resolves the map a request names, answering the request itself when
// it cannot. The name is only ever compared with the store's own entries.
func (s *Server) findMap(w http.ResponseWriter, r *http.Request) (*mapping.Declaration, *mapping.Map, bool) {
	decl, ok := s.mapStore(w)
	if !ok {
		return nil, nil, false
	}
	m, err := decl.Find(chi.URLParam(r, "name"))
	if err != nil {
		writeMapErr(w, err)
		return nil, nil, false
	}
	return decl, m, true
}

// manageMap is findMap for a request that changes or packs the map.
func (s *Server) manageMap(w http.ResponseWriter, r *http.Request) (*mapping.Declaration, *mapping.Map, bool) {
	decl, m, ok := s.findMap(w, r)
	if !ok {
		return nil, nil, false
	}
	if !refuseUnmanaged(w, decl) {
		return nil, nil, false
	}
	return decl, m, true
}

// refuseUnmanaged answers a request to change a store the dashboard cannot
// change yet, and reports whether the request may go on.
func refuseUnmanaged(w http.ResponseWriter, decl *mapping.Declaration) bool {
	hint := manageHint(decl)
	if hint == "" {
		return true
	}
	writeErr(w, http.StatusConflict, codeConflict, hint)
	return false
}

// writeMapErr answers a request with what went wrong with a map.
func writeMapErr(w http.ResponseWriter, err error) {
	var (
		missing    *mapping.ErrNoSuchMap
		unreadable *mapping.ErrStoreUnreadable
		active     *mapping.ErrMapIsActive
		noGrid     *mapping.ErrNoGrid
		exists     *mapping.ErrMapExists
		notArchive *mapping.ErrNotAMapArchive
	)
	switch {
	case errors.As(err, &missing):
		writeErr(w, http.StatusNotFound, codeNotFound, "no map named "+missing.Name)
	case errors.As(err, &unreadable):
		writeErr(w, http.StatusForbidden, codeForbidden,
			"The map store at "+unreadable.Store+" cannot be read by the user EMOS runs as.")
	case errors.As(err, &active):
		writeErr(w, http.StatusConflict, codeConflict,
			active.Name+" is the active map. Make another map active before deleting it.")
	case errors.As(err, &noGrid):
		writeErr(w, http.StatusConflict, codeConflict,
			noGrid.Name+" has no occupancy grid, so a recipe could not load it.")
	case errors.As(err, &exists):
		writeErr(w, http.StatusConflict, codeConflict,
			"A map named "+exists.Name+" is already in the store. Delete it first to replace it.")
	case errors.As(err, &notArchive):
		writeErr(w, http.StatusBadRequest, codeBadRequest,
			"The file is not a map archive exported by EMOS: "+notArchive.Reason+".")
	default:
		writeErr(w, http.StatusInternalServerError, codeInternal, err.Error())
	}
}

// writeToolErr is writeMapErr for a request a vendor's tool worked on. The
// last line the tool printed goes into the answer, all of it into the log.
func (s *Server) writeToolErr(w http.ResponseWriter, err error, said *bytes.Buffer) {
	if out := strings.TrimSpace(said.String()); out != "" {
		s.log.Error("the robot's mapping tool failed", "error", err, "output", out)
	}
	writeMapErr(w, withLastLine(err, said))
}

// withLastLine adds the last line a failed tool printed to its error.
func withLastLine(err error, said *bytes.Buffer) error {
	out := strings.TrimSpace(said.String())
	if out == "" {
		return err
	}
	return fmt.Errorf("%w: %s", err, out[strings.LastIndexByte(out, '\n')+1:])
}

func (s *Server) handleMapGet(w http.ResponseWriter, r *http.Request) {
	decl, m, ok := s.findMap(w, r)
	if !ok {
		return
	}
	detail := MapDetail{MapView: mapView(m), Path: m.Path}
	if record := m.ReadRecord(); record != nil {
		detail.CreatedAt = record.CreatedAt
		detail.DurationS = record.DurationS
		detail.Points = record.Points
		detail.Environment = record.Backend.Environment
		detail.Robot = record.Robot.Name
	}
	if decl.Kind == mapping.KindNative {
		detail.ArchiveBytes = m.ArchiveSize()
	}
	writeJSON(w, http.StatusOK, detail)
}

// handleMapImage serves a map's picture. Its occupancy grid, or for a map
// without one the preview its mapping session left.
func (s *Server) handleMapImage(w http.ResponseWriter, r *http.Request) {
	_, m, ok := s.findMap(w, r)
	if !ok {
		return
	}
	// Revalidated on every use
	w.Header().Set("Cache-Control", "private, no-cache")
	if m.Grid == "" {
		preview := filepath.Join(m.Path, mapping.PreviewFile)
		if info, err := os.Stat(preview); err != nil || info.IsDir() {
			writeErr(w, http.StatusNotFound, codeNotFound, "this map has no picture")
			return
		}
		http.ServeFile(w, r, preview)
		return
	}
	picture, modified, err := mapping.RenderGrid(m.Grid)
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, codeBadRequest, "the map's grid cannot be drawn: "+err.Error())
		return
	}
	http.ServeContent(w, r, "map.png", modified, bytes.NewReader(picture))
}

func (s *Server) handleMapUse(w http.ResponseWriter, r *http.Request) {
	decl, m, ok := s.manageMap(w, r)
	if !ok {
		return
	}
	if decl.Kind == mapping.KindVendor && s.mapSessions.active() != nil {
		// A vendor's tool restarts localization on the map it makes active.
		writeErr(w, http.StatusConflict, codeConflict,
			"The robot is mapping. Save or discard the mapping session before making a map active.")
		return
	}
	var said bytes.Buffer
	if err := decl.Use(m.Name, mapping.HelperRunner(decl, mapping.HelperSocket, &said)); err != nil {
		s.writeToolErr(w, err, &said)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleMapDelete(w http.ResponseWriter, r *http.Request) {
	decl, m, ok := s.manageMap(w, r)
	if !ok {
		return
	}
	if ms := s.mapSessions.active(); ms != nil && ms.building() == m.Name {
		writeErr(w, http.StatusConflict, codeConflict,
			m.Name+" is being built. Discard the mapping session to remove it.")
		return
	}
	var said bytes.Buffer
	if err := decl.Remove(m.Name, mapping.HelperRunner(decl, mapping.HelperSocket, &said)); err != nil {
		s.writeToolErr(w, err, &said)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleMapArchive sends a map as the archive 'emos map export' makes. A
// failure after the first byte can only cut the download short.
func (s *Server) handleMapArchive(w http.ResponseWriter, r *http.Request) {
	decl, m, ok := s.manageMap(w, r)
	if !ok {
		return
	}
	if decl.Kind == mapping.KindNative {
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition",
			mime.FormatMediaType("attachment", map[string]string{"filename": m.Name + ".zip"}))
		if err := decl.WriteArchive(w, m); err != nil {
			s.log.Error("map download cut short", "map", m.Name, "error", err)
		}
		return
	}

	// A vendor's tool packs the map into a file of its own naming first.
	dir, err := scratchDir(".download-")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, codeInternal, err.Error())
		return
	}
	defer os.RemoveAll(dir)
	var said bytes.Buffer
	archive, err := decl.Export(m.Name, dir, false, mapping.HelperRunner(decl, mapping.HelperSocket, &said))
	if err != nil {
		s.writeToolErr(w, err, &said)
		return
	}
	if archive == "" {
		// The tool reported success, so its last line does not say what failed.
		s.log.Error("the robot's mapping tool left no archive", "map", m.Name, "output", strings.TrimSpace(said.String()))
		writeErr(w, http.StatusInternalServerError, codeInternal,
			"The robot's software ran its export, but no archive appeared. What it printed is in the dashboard's log.")
		return
	}
	w.Header().Set("Content-Disposition",
		mime.FormatMediaType("attachment", map[string]string{"filename": filepath.Base(archive)}))
	http.ServeFile(w, r, archive)
}

// scratchDir makes a directory for one map transfer, beside the exported
// archives. The caller removes it.
func scratchDir(pattern string) (string, error) {
	if err := os.MkdirAll(config.MapArchivesDir, 0o755); err != nil {
		return "", err
	}
	return os.MkdirTemp(config.MapArchivesDir, pattern)
}

// handleMapImport takes an archive as the request's body and unpacks it into
// the store. The map's name is the one inside the archive.
func (s *Server) handleMapImport(w http.ResponseWriter, r *http.Request) {
	decl, ok := s.mapStore(w)
	if !ok || !refuseUnmanaged(w, decl) {
		return
	}
	dir, err := scratchDir(".upload-")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, codeInternal, err.Error())
		return
	}
	defer os.RemoveAll(dir)
	archive := filepath.Join(dir, "map.zip")
	upload, err := os.Create(archive)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, codeInternal, err.Error())
		return
	}
	_, err = io.Copy(upload, http.MaxBytesReader(w, r.Body, maxMapUpload))
	if closeErr := upload.Close(); err == nil {
		err = closeErr
	}
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		writeErr(w, http.StatusRequestEntityTooLarge, codeBadRequest, "the archive is larger than an import takes")
		return
	case err != nil:
		writeErr(w, http.StatusBadRequest, codeBadRequest, "the upload did not complete: "+err.Error())
		return
	}
	if decl.Kind == mapping.KindVendor {
		// A vendor's tool names the map after the archive, and replaces a map
		// of that name.
		name, err := mapping.ArchiveMap(archive)
		if err != nil {
			writeMapErr(w, err)
			return
		}
		var missing *mapping.ErrNoSuchMap
		if _, err := decl.Find(name); !errors.As(err, &missing) {
			if err == nil {
				err = &mapping.ErrMapExists{Name: name}
			}
			writeMapErr(w, err)
			return
		}
		named := filepath.Join(dir, name+".zip")
		if err := os.Rename(archive, named); err != nil {
			writeErr(w, http.StatusInternalServerError, codeInternal, err.Error())
			return
		}
		archive = named
	}
	var said bytes.Buffer
	built, err := decl.Import(archive, "", mapping.HelperRunner(decl, mapping.HelperSocket, &said))
	if err != nil {
		s.writeToolErr(w, err, &said)
		return
	}
	writeJSON(w, http.StatusCreated, mapView(built))
}

// isMapTransfer reports whether a request moves a map archive, which takes as
// long as the link needs.
func isMapTransfer(r *http.Request) bool {
	path := r.URL.Path
	return strings.HasPrefix(path, "/api/v1/maps/") &&
		(strings.HasSuffix(path, "/archive") || path == "/api/v1/maps/import")
}
