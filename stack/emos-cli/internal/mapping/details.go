package mapping

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"gopkg.in/yaml.v3"
)

// Files a mapping session EMOS runs writes into a map's directory.
const (
	// PreviewFile is the picture of the map so far, rewritten while driving.
	PreviewFile = "preview.png"
	// StateFile is what the session knows of the map so far, rewritten with
	// the preview.
	StateFile = "state.json"
	// RecordFile is what the session recorded about the finished map.
	RecordFile = "map.json"
)

// Grid is what a map's occupancy grid says about itself.
type Grid struct {
	// Resolution is the size of a cell, in metres.
	Resolution float64
	// Origin is where the grid's lower-left corner is in the map, in metres.
	Origin [2]float64
	// Width and Height are in cells.
	Width, Height int
}

// gridYAML is a ROS map_server YAML.
type gridYAML struct {
	Image          string    `yaml:"image"`
	Resolution     float64   `yaml:"resolution"`
	Origin         []float64 `yaml:"origin"`
	Negate         any       `yaml:"negate"`
	OccupiedThresh *float64  `yaml:"occupied_thresh"`
	FreeThresh     *float64  `yaml:"free_thresh"`
}

// map_server's thresholds, for a YAML that names none.
const (
	defaultOccupiedThresh = 0.65
	defaultFreeThresh     = 0.196
)

// maxGridCells bounds the image a grid's header may claim.
const maxGridCells = 1 << 26

func readGridYAML(path string) (*gridYAML, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var y gridYAML
	if err := yaml.Unmarshal(data, &y); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	if y.Image == "" {
		return nil, fmt.Errorf("%s names no image", filepath.Base(path))
	}
	return &y, nil
}

// imagePath is the grid image a YAML names. The file of that name beside the
// YAML wins.
func (y *gridYAML) imagePath(yamlPath string) string {
	dir := filepath.Dir(yamlPath)
	if beside := filepath.Join(dir, filepath.Base(y.Image)); fileExists(beside) {
		return beside
	}
	if filepath.IsAbs(y.Image) {
		return y.Image
	}
	return filepath.Join(dir, y.Image)
}

func (y *gridYAML) negated() bool {
	switch v := y.Negate.(type) {
	case bool:
		return v
	case int:
		return v != 0
	}
	return false
}

// ReadGrid describes the occupancy grid the YAML at path names.
func ReadGrid(path string) (*Grid, error) {
	y, err := readGridYAML(path)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(y.imagePath(path))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	header, err := readPGMHeader(bufio.NewReader(f))
	if err != nil {
		return nil, err
	}
	grid := &Grid{Resolution: y.Resolution, Width: header.width, Height: header.height}
	if len(y.Origin) >= 2 {
		grid.Origin = [2]float64{y.Origin[0], y.Origin[1]}
	}
	return grid, nil
}

// The colours of a rendered grid, the ones the mapping session's preview uses.
var gridPalette = color.Palette{
	color.RGBA{245, 245, 245, 255}, // free
	color.RGBA{160, 160, 160, 255}, // unknown
	color.RGBA{30, 30, 30, 255},    // occupied
}

const (
	cellFree = iota
	cellUnknown
	cellOccupied
)

// RenderGrid returns the occupancy grid the YAML at path names as a PNG, and
// when the grid last changed. Cells are sorted into free, unknown and occupied
// as map_server does.
func RenderGrid(path string) ([]byte, time.Time, error) {
	y, err := readGridYAML(path)
	if err != nil {
		return nil, time.Time{}, err
	}
	f, err := os.Open(y.imagePath(path))
	if err != nil {
		return nil, time.Time{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, time.Time{}, err
	}
	r := bufio.NewReader(f)
	header, err := readPGMHeader(r)
	if err != nil {
		return nil, time.Time{}, err
	}
	values, err := header.readValues(r)
	if err != nil {
		return nil, time.Time{}, err
	}

	occupied, free := defaultOccupiedThresh, defaultFreeThresh
	if y.OccupiedThresh != nil {
		occupied = *y.OccupiedThresh
	}
	if y.FreeThresh != nil {
		free = *y.FreeThresh
	}
	negate := y.negated()
	// One class per grey level, so a cell costs a lookup.
	var classes [256]uint8
	for v := range classes {
		p := float64(255-v) / 255
		if negate {
			p = float64(v) / 255
		}
		switch {
		case p > occupied:
			classes[v] = cellOccupied
		case p < free:
			classes[v] = cellFree
		default:
			classes[v] = cellUnknown
		}
	}

	img := image.NewPaletted(image.Rect(0, 0, header.width, header.height), gridPalette)
	for i, v := range values {
		img.Pix[i] = classes[v]
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		return nil, time.Time{}, err
	}
	return out.Bytes(), info.ModTime(), nil
}

// pgmHeader is the header of a Netpbm greyscale image.
type pgmHeader struct {
	plain         bool // P2: values as text
	width, height int
	maxval        int
}

func readPGMHeader(r *bufio.Reader) (*pgmHeader, error) {
	magic, err := pgmToken(r)
	if err != nil {
		return nil, err
	}
	if magic != "P5" && magic != "P2" {
		return nil, errors.New("the grid image is not a PGM file")
	}
	h := &pgmHeader{plain: magic == "P2"}
	for _, field := range []*int{&h.width, &h.height, &h.maxval} {
		token, err := pgmToken(r)
		if err != nil {
			return nil, err
		}
		if *field, err = strconv.Atoi(token); err != nil || *field <= 0 {
			return nil, errors.New("the grid image's header is damaged")
		}
	}
	// Divided, because the product of a damaged header's sizes can overflow.
	if h.maxval > 65535 || h.width > maxGridCells/h.height {
		return nil, errors.New("the grid image's header is damaged")
	}
	return h, nil
}

// pgmToken reads the next header token, past whitespace and # comments. It
// consumes the one whitespace byte that ends the token, which after maxval is
// what separates the header from the pixels.
func pgmToken(r *bufio.Reader) (string, error) {
	var token []byte
	for {
		b, err := r.ReadByte()
		if err != nil {
			if err == io.EOF && len(token) > 0 {
				return string(token), nil
			}
			return "", errors.New("the grid image's header is cut short")
		}
		switch {
		case b == '#' && len(token) == 0:
			if _, err := r.ReadString('\n'); err != nil {
				return "", errors.New("the grid image's header is cut short")
			}
		case b == ' ' || b == '\t' || b == '\n' || b == '\r':
			if len(token) > 0 {
				return string(token), nil
			}
		default:
			token = append(token, b)
		}
	}
}

// readValues reads the pixels after the header, scaled to 0..255.
func (h *pgmHeader) readValues(r *bufio.Reader) ([]uint8, error) {
	cut := errors.New("the grid image is cut short")
	n := h.width * h.height
	values := make([]uint8, n)
	scale := func(v int) uint8 {
		if v > h.maxval {
			v = h.maxval
		}
		return uint8(v * 255 / h.maxval)
	}
	switch {
	case h.plain:
		for i := range values {
			token, err := pgmToken(r)
			if err != nil {
				return nil, cut
			}
			v, err := strconv.Atoi(token)
			if err != nil || v < 0 {
				return nil, errors.New("the grid image is damaged")
			}
			values[i] = scale(v)
		}
	case h.maxval < 256:
		if _, err := io.ReadFull(r, values); err != nil {
			return nil, cut
		}
		if h.maxval != 255 {
			for i, v := range values {
				values[i] = scale(int(v))
			}
		}
	default:
		// Two bytes a pixel, most significant first.
		raw := make([]byte, 2*n)
		if _, err := io.ReadFull(r, raw); err != nil {
			return nil, cut
		}
		for i := range values {
			values[i] = scale(int(raw[2*i])<<8 | int(raw[2*i+1]))
		}
	}
	return values, nil
}

// Record is what a mapping session EMOS ran recorded about its map.
type Record struct {
	CreatedAt string  `json:"created_at"`
	DurationS float64 `json:"duration_s"`
	Points    int     `json:"points"`
	Robot     struct {
		Name string `json:"name"`
	} `json:"robot"`
	Backend struct {
		Name        string `json:"name"`
		Version     string `json:"version"`
		Environment string `json:"environment"`
	} `json:"backend"`
}

// ReadRecord returns the record a session left in a map's directory, or nil
// for a map without one: every map EMOS did not build.
func (m *Map) ReadRecord() *Record {
	data, err := os.ReadFile(filepath.Join(m.Path, RecordFile))
	if err != nil {
		return nil
	}
	var record Record
	if json.Unmarshal(data, &record) != nil {
		return nil
	}
	return &record
}

// Progress is how far a map being built has come.
type Progress struct {
	// Points is how many points the map holds.
	Points int
	// Updated is when the session last redrew the preview.
	Updated time.Time
}

// ReadProgress returns what the session building a map in dir last recorded
// of it, or nil when there is nothing to read.
func ReadProgress(dir string) *Progress {
	f, err := os.Open(filepath.Join(dir, StateFile))
	if err != nil {
		return nil
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return nil
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil
	}
	// The session rewrites the file in place
	after, err := f.Stat()
	if err != nil || !after.ModTime().Equal(before.ModTime()) || after.Size() != before.Size() {
		return nil
	}
	var state struct {
		Points *int `json:"points"`
	}
	if json.Unmarshal(data, &state) != nil || state.Points == nil {
		return nil
	}
	return &Progress{Points: *state.Points, Updated: after.ModTime()}
}

// ArchiveSize is how many bytes of files an archive of the map packs, before
// compression.
func (m *Map) ArchiveSize() int64 {
	files, err := mapFiles(m.Path, false)
	if err != nil {
		return 0
	}
	var total int64
	for _, f := range files {
		total += f.info.Size()
	}
	return total
}
