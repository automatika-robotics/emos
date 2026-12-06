package plugin

// CMake arguments a manifest declares for a source.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/automatika-robotics/emos-cli/internal/config"
)

// metaFile sits in the workspace root. colcon reads a file of this name there
// on its own, so a build run by hand gets the same arguments.
const metaFile = "colcon.meta"

// colconMeta is the part of colcon's meta file format written here.
type colconMeta struct {
	Paths map[string]packageMeta `json:"paths"` // keyed by package dir, relative to the file
}

type packageMeta struct {
	CMakeArgs []string `json:"cmake-args"`
}

// applyCMakeArgs writes the meta file for the next build, or removes it when
// no manifest declares arguments. When the arguments change, the build tree is
// set aside too.
func applyCMakeArgs(tx *txn) error {
	meta, err := buildMeta()
	if err != nil {
		return err
	}
	path := filepath.Join(config.WorkspaceDir, metaFile)
	if old, _ := os.ReadFile(path); bytes.Equal(old, meta) {
		return nil
	}
	for _, p := range []string{path, filepath.Join(config.WorkspaceDir, "build")} {
		if err := tx.setAside(p); err != nil {
			return err
		}
	}
	if meta == nil {
		return nil
	}
	return os.WriteFile(path, meta, 0o644)
}

// buildMeta renders the meta file from the manifests in the workspace. It
// returns nil when none of them declares CMake arguments.
func buildMeta() ([]byte, error) {
	args, err := sourceCMakeArgs()
	if err != nil || len(args) == 0 {
		return nil, err
	}
	meta := colconMeta{Paths: map[string]packageMeta{}}
	for source, extra := range args {
		dirs, err := packageDirs(source)
		if err != nil {
			return nil, fmt.Errorf("source %s: %w", source, err)
		}
		if len(dirs) == 0 {
			return nil, fmt.Errorf("source %s declares cmake_args but holds no CMake package", source)
		}
		for _, dir := range dirs {
			// The build type is repeated so the result does not depend on
			// whether colcon appends a package's list to the command line's
			// or replaces it.
			meta.Paths[dir] = packageMeta{CMakeArgs: append([]string{cmakeBuildType}, extra...)}
		}
	}
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// sourceCMakeArgs collects the CMake arguments declared by the manifests of
// the plugins in the workspace, keyed by source directory. A source several
// plugins share gets the arguments of all of them.
func sourceCMakeArgs() (map[string][]string, error) {
	entries, err := os.ReadDir(config.PluginSrcDir())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	args := map[string][]string{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		manifest, err := LoadManifest(filepath.Join(config.PluginSrcDir(), e.Name()))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		if manifest == nil {
			continue
		}
		for _, s := range manifest.Sources {
			name := s.PackageName()
			for _, arg := range s.CMakeArgs {
				if !slices.Contains(args[name], arg) {
					args[name] = append(args[name], arg)
				}
			}
		}
	}
	return args, nil
}

// packageDirs lists the CMake packages of a source, relative to the workspace
func packageDirs(source string) ([]string, error) {
	root := filepath.Join(config.PluginSrcDir(), source)
	var dirs []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		if path != root && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		holds := func(name string) bool {
			_, err := os.Stat(filepath.Join(path, name))
			return err == nil
		}
		if !holds("package.xml") && !holds("CMakeLists.txt") {
			return nil
		}
		rel, err := filepath.Rel(config.WorkspaceDir, path)
		if err != nil {
			return err
		}
		dirs = append(dirs, filepath.ToSlash(rel))
		return filepath.SkipDir
	})
	return dirs, err
}
