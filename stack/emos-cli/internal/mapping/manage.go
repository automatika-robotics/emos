package mapping

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ErrNoSuchMap is returned when the named map is not in the store.
type ErrNoSuchMap struct {
	Name  string
	Store string
}

func (e *ErrNoSuchMap) Error() string {
	return fmt.Sprintf("no map named %q in %s", e.Name, e.Store)
}

// ErrNoSuchArchive is returned when an archive to import is not on disk.
type ErrNoSuchArchive struct{ Path string }

func (e *ErrNoSuchArchive) Error() string {
	return fmt.Sprintf("no archive at %s", e.Path)
}

// ErrMapIsActive refuses to delete the map the robot is currently using.
type ErrMapIsActive struct{ Name string }

func (e *ErrMapIsActive) Error() string {
	return fmt.Sprintf("%q is the active map", e.Name)
}

// Remove deletes a map from the store.
//
// The path always comes from List rather than from the caller, and the active
// map is refused outright. As with every vendor command, the store settles
// whether it worked, not the exit code.
func (d *Declaration) Remove(name string, run Runner) error {
	if err := d.checkLocal(); err != nil {
		return err
	}
	target, err := d.Find(name)
	if err != nil {
		return err
	}
	if target.Active {
		return &ErrMapIsActive{Name: name}
	}

	if d.Kind == KindNative || (len(d.Vendor.Remove) == 0 && !d.Vendor.RequiresRoot) {
		return os.RemoveAll(target.Path)
	}
	if err := run(VerbRemove, mapValues(target)); err != nil {
		return err
	}
	var missing *ErrNoSuchMap
	if _, err := d.Find(name); errors.As(err, &missing) {
		return nil
	} else if err != nil {
		return err
	}
	return fmt.Errorf("the remove command ran but %s is still there", target.Path)
}

// Use makes a map the active one by running the declared apply, then
// after_apply.
//
// The exit code is not trusted: the active link is re-read after apply.
func (d *Declaration) Use(name string, run Runner) error {
	if d.Kind == KindNative {
		return d.useNative(name)
	}
	if err := d.checkLocal(); err != nil {
		return err
	}
	if len(d.Vendor.Apply) == 0 {
		return fmt.Errorf("this robot's plugin declares no way to make a map active")
	}
	target, err := d.Find(name)
	if err != nil {
		return err
	}

	if err := run(VerbApply, mapValues(target)); err != nil {
		return fmt.Errorf("apply map: %w", err)
	}
	active, err := d.ActiveName()
	if err != nil {
		return err
	}
	if active != target.Name {
		if active == "" {
			return fmt.Errorf("the apply ran but no map is marked active")
		}
		return fmt.Errorf("the apply ran but the active map is still %q", active)
	}
	if len(d.Vendor.AfterApply) > 0 {
		if err := run(VerbAfterApply, mapValues(target)); err != nil {
			return fmt.Errorf("%q is active, but the follow-up command failed: %w", target.Name, err)
		}
	}
	return nil
}

// Export packages a map for copying off the robot, returning the archive path
// when it can be identified.
//
// Vendors commonly package only the *active* map and take no argument, so a
// name that is not the active one is refused. Vendors also choose where the
// archive lands so it is moved into dest, somewhere predictable and
// provider-independent. Empty dest leaves it. When the move fails, the path
// returned is where the archive still is. A tool that takes `{dest}` writes
// into dest itself.
//
// With debug, for a map EMOS built itself, the archive holds raw data and logs.
func (d *Declaration) Export(name, dest string, debug bool, run Runner) (string, error) {
	if d.Kind == KindNative {
		return d.exportNative(name, dest, debug)
	}
	if debug {
		return "", fmt.Errorf("a debug export is for maps EMOS builds itself; this robot maps with its own software")
	}
	if err := d.checkLocal(); err != nil {
		return "", err
	}
	if len(d.Vendor.Export) == 0 {
		return "", fmt.Errorf("this robot's plugin declares no way to export a map")
	}
	target, err := d.Find(name)
	if err != nil {
		return "", err
	}
	export := strings.Join(d.Vendor.Export, " ")
	namesMap := strings.Contains(export, "{name}") || strings.Contains(export, "{path}")
	if !target.Active && !namesMap {
		return "", fmt.Errorf(
			"this robot can only export the active map, and %q is not it", name)
	}

	values, exportDir := mapValues(target), d.Vendor.ExportDir
	direct := strings.Contains(export, "{dest}")
	if direct {
		if err := os.MkdirAll(dest, 0o755); err != nil {
			return "", err
		}
		abs, err := filepath.Abs(dest)
		if err != nil {
			return "", err
		}
		values.Dest, exportDir = abs, abs
	}

	before := snapshotDir(exportDir)
	if err := run(VerbExport, values); err != nil {
		return "", err
	}
	archive := newestNew(exportDir, before, direct)
	if archive == "" || dest == "" || direct {
		return archive, nil
	}
	return relocate(archive, dest)
}

// relocate moves the archive src into the dest directory, copying when the two
// are on different filesystems. An archive of the same name is never replaced.
func relocate(src, dest string) (string, error) {
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return src, err
	}
	target := filepath.Join(dest, filepath.Base(src))
	if _, err := os.Lstat(target); err == nil {
		return src, fmt.Errorf("%s already exists", target)
	}
	switch err := os.Rename(src, target); {
	case err == nil:
		return target, nil
	case !errors.Is(err, syscall.EXDEV):
		return src, err
	}
	if err := copyFile(src, target); err != nil {
		return src, err
	}
	// The copy is what matters; an original left behind is harmless.
	_ = os.Remove(src)
	return target, nil
}

// copyFile copies src to a new file dst, removing dst again if the copy fails.
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(dst)
		return err
	}
	return nil
}

// Find resolves a map name against the store.
func (d *Declaration) Find(name string) (*Map, error) {
	maps, err := d.List()
	if err != nil {
		return nil, err
	}
	for i := range maps {
		if maps[i].Name == name {
			return &maps[i], nil
		}
	}
	return nil, &ErrNoSuchMap{Name: name, Store: d.Store()}
}

// ActiveName returns the name of the active map, or "" when none is marked.
func (d *Declaration) ActiveName() (string, error) {
	maps, err := d.List()
	if err != nil {
		return "", err
	}
	for _, m := range maps {
		if m.Active {
			return m.Name, nil
		}
	}
	return "", nil
}

// mapValues are the values for a command acting on a map in the store.
func mapValues(m *Map) Values {
	return Values{Name: m.Name, Path: m.Path}
}

// snapshotDir records the entries in dir as they are, so one appearing later
// can be named.
func snapshotDir(dir string) map[string]os.FileInfo {
	seen := map[string]os.FileInfo{}
	if dir == "" {
		return seen
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return seen
	}
	for _, e := range entries {
		info, _ := e.Info()
		seen[e.Name()] = info
	}
	return seen
}

// newestNew returns the most recently modified file in dir that was not in
// before, or "" when the directory is unknown or no file appeared. An archive
// is a file, so directories are skipped. With rewritten, a file written again
// since before counts too, for a tool that replaces an archive of the same
// name.
func newestNew(dir string, before map[string]os.FileInfo, rewritten bool) string {
	if dir == "" {
		return ""
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	best, bestPath := int64(-1), ""
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if was, seen := before[e.Name()]; seen {
			same := was != nil && was.ModTime().Equal(info.ModTime())
			if !rewritten || same {
				continue
			}
		}
		if ts := info.ModTime().UnixNano(); ts > best {
			best, bestPath = ts, filepath.Join(dir, e.Name())
		}
	}
	return bestPath
}

// Import unpacks an archive produced by Export into the store and returns the
// map that appeared.
//
// A bare filename is looked up in dest so an export and an import round-trip
// without the operator retyping a path.
func (d *Declaration) Import(archive, dest string, run Runner) (*Map, error) {
	if d.Kind == KindNative {
		abs, err := findArchive(archive, dest)
		if err != nil {
			return nil, err
		}
		return d.importNative(abs)
	}
	if err := d.checkLocal(); err != nil {
		return nil, err
	}
	if len(d.Vendor.Import) == 0 {
		return nil, fmt.Errorf("this robot's plugin declares no way to import a map")
	}
	abs, err := findArchive(archive, dest)
	if err != nil {
		return nil, err
	}

	before, err := d.snapshot()
	if err != nil {
		return nil, err
	}
	if err := run(VerbImport, Values{Path: abs}); err != nil {
		return nil, fmt.Errorf("import map: %w", err)
	}
	if m := d.appeared(before); m != nil {
		return m, nil
	}
	return nil, fmt.Errorf(
		"the import ran but no new map appeared in %s; a map of the same name may already be there",
		d.Store())
}

// findArchive returns the absolute path of an archive to import. A bare
// filename that is not in the working directory is looked up in dest.
func findArchive(archive, dest string) (string, error) {
	path := archive
	if _, err := os.Stat(path); err != nil && dest != "" && filepath.Base(archive) == archive {
		path = filepath.Join(dest, archive)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", &ErrNoSuchArchive{Path: archive}
	}
	if info.IsDir() {
		return "", fmt.Errorf("%s is a directory, not an archive", path)
	}
	return filepath.Abs(path)
}
