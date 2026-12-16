package mapping

import (
	"archive/zip"
	"bytes"
	"image/png"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

// writeGrid puts a map_server YAML and its image into dir and returns the
// YAML's path.
func writeGrid(t *testing.T, dir, yaml string, image []byte) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "occ_grid.pgm"), image, 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "occ_grid.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// What the mapping session writes: free 254, unknown 205, occupied 0.
const sessionYAML = "image: occ_grid.pgm\nresolution: 0.05\norigin: [-1.5000, -2.2500, 0.0]\n" +
	"negate: 0\noccupied_thresh: 0.65\nfree_thresh: 0.196\n"

func rawPGM(width, height int, pixels ...byte) []byte {
	header := []byte("P5\n" + itoa(width) + " " + itoa(height) + "\n255\n")
	return append(header, pixels...)
}

func itoa(n int) string {
	digits := ""
	for ; n > 0; n /= 10 {
		digits = string(rune('0'+n%10)) + digits
	}
	return digits
}

// classes decodes a rendered grid into its cells' palette indices.
func classes(t *testing.T, picture []byte) (width, height int, cells []uint8) {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(picture))
	if err != nil {
		t.Fatalf("the picture is not a PNG: %v", err)
	}
	bounds := img.Bounds()
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			r, _, _, _ := img.At(x, y).RGBA()
			switch r >> 8 {
			case 245:
				cells = append(cells, cellFree)
			case 160:
				cells = append(cells, cellUnknown)
			case 30:
				cells = append(cells, cellOccupied)
			default:
				t.Fatalf("pixel (%d,%d) has a colour outside the palette", x, y)
			}
		}
	}
	return bounds.Dx(), bounds.Dy(), cells
}

func TestReadGridDescribesTheSessionsGrid(t *testing.T) {
	path := writeGrid(t, t.TempDir(), sessionYAML, rawPGM(3, 2, 254, 205, 0, 0, 0, 254))
	grid, err := ReadGrid(path)
	if err != nil {
		t.Fatalf("ReadGrid: %v", err)
	}
	if grid.Width != 3 || grid.Height != 2 || grid.Resolution != 0.05 {
		t.Errorf("grid = %+v", grid)
	}
	if grid.Origin != [2]float64{-1.5, -2.25} {
		t.Errorf("origin = %v", grid.Origin)
	}
}

func TestRenderGridSortsCellsAsMapServerDoes(t *testing.T) {
	path := writeGrid(t, t.TempDir(), sessionYAML, rawPGM(3, 2, 254, 205, 0, 0, 0, 254))
	picture, modified, err := RenderGrid(path)
	if err != nil {
		t.Fatalf("RenderGrid: %v", err)
	}
	if modified.IsZero() {
		t.Error("no modification time for the grid")
	}
	width, height, cells := classes(t, picture)
	if width != 3 || height != 2 {
		t.Fatalf("picture is %dx%d, want 3x2", width, height)
	}
	want := []uint8{cellFree, cellUnknown, cellOccupied, cellOccupied, cellOccupied, cellFree}
	if !bytes.Equal(cells, want) {
		t.Errorf("cells = %v, want %v", cells, want)
	}
}

func TestRenderGridReadsWhatAnImageEditorSaves(t *testing.T) {
	// Plain PGM with a comment, as GIMP writes after a grid was edited by hand.
	plain := []byte("P2\n# Created by GIMP\n2 2\n255\n254 0\n205 254\n")
	path := writeGrid(t, t.TempDir(), sessionYAML, plain)
	picture, _, err := RenderGrid(path)
	if err != nil {
		t.Fatalf("RenderGrid: %v", err)
	}
	_, _, cells := classes(t, picture)
	if want := []uint8{cellFree, cellOccupied, cellUnknown, cellFree}; !bytes.Equal(cells, want) {
		t.Errorf("cells = %v, want %v", cells, want)
	}
}

func TestRenderGridHonoursNegateAndMaxval(t *testing.T) {
	// Negated: bright is occupied. Maxval 100, so 100 is the brightest.
	yaml := "image: occ_grid.pgm\nresolution: 0.1\norigin: [0, 0, 0]\nnegate: 1\n"
	image := append([]byte("P5\n2 1\n100\n"), 100, 0)
	picture, _, err := RenderGrid(writeGrid(t, t.TempDir(), yaml, image))
	if err != nil {
		t.Fatalf("RenderGrid: %v", err)
	}
	_, _, cells := classes(t, picture)
	if want := []uint8{cellOccupied, cellFree}; !bytes.Equal(cells, want) {
		t.Errorf("cells = %v, want %v", cells, want)
	}
}

func TestTheGridImageBesideTheYAMLWinsOverAnAbsolutePath(t *testing.T) {
	// A vendor's YAML can name the image through the store's active link, which
	// is another map's image for every map but the active one.
	store := t.TempDir()
	other := filepath.Join(store, "other")
	writeGrid(t, other, sessionYAML, rawPGM(1, 1, 0))
	yaml := "image: " + filepath.Join(other, "occ_grid.pgm") + "\nresolution: 0.1\norigin: [0, 0, 0]\n"
	path := writeGrid(t, filepath.Join(store, "mine"), yaml, rawPGM(2, 2, 254, 254, 254, 254))
	grid, err := ReadGrid(path)
	if err != nil {
		t.Fatalf("ReadGrid: %v", err)
	}
	if grid.Width != 2 || grid.Height != 2 {
		t.Errorf("read the other map's image: %+v", grid)
	}

	// With no image beside it, the absolute path is all there is.
	if err := os.Remove(filepath.Join(store, "mine", "occ_grid.pgm")); err != nil {
		t.Fatal(err)
	}
	if grid, err = ReadGrid(path); err != nil || grid.Width != 1 {
		t.Errorf("grid = %+v, err = %v; want the image the YAML names", grid, err)
	}
}

func TestADamagedGridIsRefused(t *testing.T) {
	for name, image := range map[string][]byte{
		"not a pgm":      []byte("\x89PNG\r\n"),
		"cut short":      rawPGM(4, 4, 254, 254),
		"size overflows": []byte("P5\n8589934592 2147483648\n255\n"),
		"absurd size":    []byte("P5\n100000 100000\n255\n"),
		"no size at all": []byte("P5\n"),
	} {
		path := writeGrid(t, t.TempDir(), sessionYAML, image)
		if _, _, err := RenderGrid(path); err == nil {
			t.Errorf("%s: rendered without an error", name)
		}
	}
	if _, err := ReadGrid(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Error("a missing YAML read without an error")
	}
}

func TestTheSessionsRecordIsRead(t *testing.T) {
	dir := t.TempDir()
	m := &Map{Name: "office", Path: dir}
	if m.ReadRecord() != nil {
		t.Error("a map without map.json has no record")
	}
	record := `{"schema_version": 1, "name": "office", "created_at": "2026-12-07T10:00:00+01:00",
		"robot": {"plugin": "p:P", "name": "Lite3"},
		"backend": {"name": "glim", "version": "1.2.2", "gpu": false, "environment": "indoor"},
		"duration_s": 184.2, "points": 4641}`
	if err := os.WriteFile(filepath.Join(dir, RecordFile), []byte(record), 0o644); err != nil {
		t.Fatal(err)
	}
	got := m.ReadRecord()
	if got == nil {
		t.Fatal("no record read")
	}
	if got.Robot.Name != "Lite3" || got.Backend.Environment != "indoor" || got.DurationS != 184.2 || got.Points != 4641 {
		t.Errorf("record = %+v", got)
	}
}

func TestWriteArchivePacksWhatExportPacks(t *testing.T) {
	decl := nativeStore(t, "office")
	target, err := decl.Find("office")
	if err != nil {
		t.Fatal(err)
	}
	// Working data a download leaves out, as an export does.
	if err := os.MkdirAll(filepath.Join(target.Path, "glim"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target.Path, "glim", "dump.bin"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	var sent bytes.Buffer
	if err := decl.WriteArchive(&sent, target); err != nil {
		t.Fatalf("WriteArchive: %v", err)
	}
	exported, err := decl.Export("office", t.TempDir(), false, noCommand(t))
	if err != nil {
		t.Fatalf("Export: %v", err)
	}

	r, err := zip.NewReader(bytes.NewReader(sent.Bytes()), int64(sent.Len()))
	if err != nil {
		t.Fatalf("what was sent is not a zip: %v", err)
	}
	var got []string
	for _, f := range r.File {
		got = append(got, f.Name)
	}
	sort.Strings(got)
	want := zipEntries(t, exported)
	sort.Strings(want)
	if len(got) == 0 || len(got) != len(want) {
		t.Fatalf("sent %v, export packs %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("sent %v, export packs %v", got, want)
		}
	}
	if target.ArchiveSize() == 0 {
		t.Error("the map's files have no size")
	}

	vendor := &Declaration{Kind: KindVendor, Vendor: &Vendor{}}
	if err := vendor.WriteArchive(&sent, target); err == nil {
		t.Error("a vendor's map was packed without its tool")
	}
}

func TestTheSessionsProgressIsRead(t *testing.T) {
	dir := t.TempDir()
	if got := ReadProgress(dir); got != nil {
		t.Errorf("progress before the first preview = %+v, want none", got)
	}
	state := filepath.Join(dir, StateFile)
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(state, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// What emos_mapping's builder writes.
	write(`{"points": 48211, "ground": {"z": -0.71, "source": "tiles", "tiles": 12, "span": 0.04},
		"occupied": 310, "free": 5120, "unknown": 990, "elapsed_s": 41.5}`)
	drawn := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	if err := os.Chtimes(state, drawn, drawn); err != nil {
		t.Fatal(err)
	}
	got := ReadProgress(dir)
	if got == nil || got.Points != 48211 || !got.Updated.Equal(drawn) {
		t.Errorf("progress = %+v", got)
	}

	// Caught while the session rewrites it.
	for _, partial := range []string{"", `{"points": 482`} {
		write(partial)
		if got := ReadProgress(dir); got != nil {
			t.Errorf("progress from %q = %+v, want none", partial, got)
		}
	}
}
