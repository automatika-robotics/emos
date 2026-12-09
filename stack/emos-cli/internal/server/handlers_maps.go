package server

import (
	"bytes"
	"errors"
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
	// Manage says the maps can be changed from here: made active, deleted,
	// imported and downloaded.
	Manage bool      `json:"manage"`
	Maps   []MapView `json:"maps"`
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

// manageable reports whether the dashboard can change this robot's maps. A
// vendor's store is changed by the vendor's own tool.
func manageable(decl *mapping.Declaration) bool {
	return decl.Kind == mapping.KindNative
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
	view := MapsView{Manage: manageable(decl), Maps: make([]MapView, 0, len(maps))}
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
// change, and reports whether the request may go on.
func refuseUnmanaged(w http.ResponseWriter, decl *mapping.Declaration) bool {
	if manageable(decl) {
		return true
	}
	writeErr(w, http.StatusNotImplemented, codeUnsupported,
		"This robot's maps are managed by its own software. Use 'emos map' in a terminal on the robot.")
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
	if manageable(decl) {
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
	if err := decl.Use(m.Name, nil); err != nil {
		writeMapErr(w, err)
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
	if err := decl.Remove(m.Name, nil); err != nil {
		writeMapErr(w, err)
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
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition",
		mime.FormatMediaType("attachment", map[string]string{"filename": m.Name + ".zip"}))
	if err := decl.WriteArchive(w, m); err != nil {
		s.log.Error("map download cut short", "map", m.Name, "error", err)
	}
}

// handleMapImport takes an archive as the request's body and unpacks it into
// the store. The map's name is the one inside the archive.
func (s *Server) handleMapImport(w http.ResponseWriter, r *http.Request) {
	decl, ok := s.mapStore(w)
	if !ok || !refuseUnmanaged(w, decl) {
		return
	}
	if err := os.MkdirAll(config.MapArchivesDir, 0o755); err != nil {
		writeErr(w, http.StatusInternalServerError, codeInternal, err.Error())
		return
	}
	upload, err := os.CreateTemp(config.MapArchivesDir, ".upload-*.zip")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, codeInternal, err.Error())
		return
	}
	defer os.Remove(upload.Name())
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
	built, err := decl.Import(upload.Name(), "", nil)
	if err != nil {
		writeMapErr(w, err)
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
