// Package recordings reads what recipes recorded. This includes runs in the recordings
// folder, their episodes, and what the files of an episode hold. Sugarcoat
// writes the folder, and changes to it go through Sugarcoat's own tool.
package recordings

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// lockFile is the file a recipe holds in the folder of its run while an episode
// of it is not saved yet.
const lockFile = "recording.lock"

// Run is one run of a recipe that recorded: a folder of the recordings.
type Run struct {
	Name string
	Path string
	// Episodes are the episodes of the run, by number.
	Episodes []Episode
	// Size is what the run takes on disk, in bytes.
	Size int64
	// Recording is set while a recipe records an episode of the run.
	Recording bool
	// Unfinished is set when a killed recipe left an episode of the run open.
	Unfinished bool
}

// Episode is one episode of a run, as its file describes it.
type Episode struct {
	Number int
	// Task is what the recipe said it records, Reason why an event kept the
	// episode, and Action the action server whose goal the episode is of. One
	// of the three is set.
	Task   string
	Reason string
	Action string
	// Goal is the goal of an action, as JSON, and Result how it ended.
	Goal   json.RawMessage
	Result string
	Start  time.Time
	// End is zero while the episode is being recorded.
	End    time.Time
	Status string
	// Files are the data files of the episode, in the folder of its run.
	Files []string
	// SentOnce is the file with what was sent once before the episode, like a map.
	SentOnce string
	// Asked are the topics the recipe records. Empty for an episode
	// that did not name them yet.
	Asked []string
	// Missing are the files of the episode that are not on disk.
	Missing []string
	// Lost are the files the recorder could not keep while it recorded.
	Lost []string
	// Size is what its files take, in bytes. Episodes of a run can share files.
	Size int64

	dir string
}

// episodeFile is an episode file as Sugarcoat writes it.
type episodeFile struct {
	Task      string          `json:"task"`
	Reason    string          `json:"reason"`
	Action    string          `json:"action"`
	Goal      json.RawMessage `json:"goal"`
	Result    string          `json:"result"`
	Start     time.Time       `json:"start"`
	End       *time.Time      `json:"end"`
	Status    string          `json:"status"`
	Files     []string        `json:"files"`
	LostFiles []string        `json:"lost_files"`
	SentOnce  string          `json:"sent_once"`
	Topics    []string        `json:"topics"`
}

// ErrNoSuchRun is returned when the named run is not in the recordings.
type ErrNoSuchRun struct{ Name, Dir string }

func (e *ErrNoSuchRun) Error() string {
	return fmt.Sprintf("no run %q in %s", e.Name, e.Dir)
}

// ErrNoSuchEpisode is returned when a run has no episode of that number.
type ErrNoSuchEpisode struct {
	Run    string
	Number int
}

func (e *ErrNoSuchEpisode) Error() string {
	return fmt.Sprintf("no episode %d in run %q", e.Number, e.Run)
}

// List returns the runs in dir, the newest first. A folder without an episode
// is left out.
func List(dir string) ([]Run, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var runs []Run
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		run, err := readRun(filepath.Join(dir, entry.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			// Removed since the folder was read.
			continue
		}
		if err != nil {
			return nil, err
		}
		if len(run.Episodes) > 0 {
			runs = append(runs, *run)
		}
	}
	sort.SliceStable(runs, func(i, j int) bool {
		return runs[i].Episodes[0].Start.After(runs[j].Episodes[0].Start)
	})
	return runs, nil
}

// Find returns the run of that name in dir. The name is only compared with the
// folders that are there.
func Find(dir, name string) (*Run, error) {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, entry := range entries {
		if entry.Name() != name || !entry.IsDir() {
			continue
		}
		run, err := readRun(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		if len(run.Episodes) > 0 {
			return run, nil
		}
	}
	return nil, &ErrNoSuchRun{Name: name, Dir: dir}
}

// Episode returns the episode of that number.
func (r *Run) Episode(number int) (*Episode, error) {
	for i := range r.Episodes {
		if r.Episodes[i].Number == number {
			return &r.Episodes[i], nil
		}
	}
	return nil, &ErrNoSuchEpisode{Run: r.Name, Number: number}
}

// Length is duration of the finished episodes of the run all together.
func (r *Run) Length() time.Duration {
	var length time.Duration
	for _, episode := range r.Episodes {
		if !episode.End.IsZero() {
			length += episode.End.Sub(episode.Start)
		}
	}
	return length
}

// WriteArchive writes the run as a zip to out.
func (r *Run) WriteArchive(out io.Writer, episode *Episode) error {
	var names []string
	if episode == nil {
		entries, err := os.ReadDir(r.Path)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if entry.Type().IsRegular() && entry.Name() != lockFile {
				names = append(names, entry.Name())
			}
		}
	} else {
		names = []string{fmt.Sprintf("episode_%d.json", episode.Number)}
		for _, name := range episode.files() {
			if !slices.Contains(episode.Missing, name) {
				names = append(names, name)
			}
		}
	}
	archive := zip.NewWriter(out)
	for _, name := range names {
		info, err := os.Stat(filepath.Join(r.Path, name))
		if err != nil {
			return err
		}
		header, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		header.Name = r.Name + "/" + name
		// Store recorded data as it is
		header.Method = zip.Store
		if strings.HasSuffix(name, ".json") {
			header.Method = zip.Deflate
		}
		packed, err := archive.CreateHeader(header)
		if err != nil {
			return err
		}
		file, err := os.Open(filepath.Join(r.Path, name))
		if err != nil {
			return err
		}
		_, err = io.Copy(packed, file)
		file.Close()
		if err != nil {
			return err
		}
	}
	return archive.Close()
}

// What is what an episode is of, in the words its file has for it.
func (e *Episode) What() string {
	switch {
	case e.Task != "":
		return e.Task
	case e.Reason != "":
		return e.Reason
	default:
		return e.Action
	}
}

// readRun reads the folder of one run.
func readRun(path string) (*Run, error) {
	run := &Run{Name: filepath.Base(path), Path: path}
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	sizes := map[string]int64{}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			// Gone since the folder was read, or nothing a recorder wrote.
			continue
		}
		sizes[entry.Name()] = info.Size()
		run.Size += info.Size()
	}
	for name := range sizes {
		digits, isEpisode := strings.CutPrefix(name, "episode_")
		digits, isJSON := strings.CutSuffix(digits, ".json")
		number, err := strconv.Atoi(digits)
		if !isEpisode || !isJSON || err != nil {
			continue
		}
		episode, err := readEpisode(path, number, sizes)
		if errors.Is(err, fs.ErrNotExist) {
			// Removed since the folder was read.
			continue
		}
		if err != nil {
			return nil, err
		}
		run.Episodes = append(run.Episodes, *episode)
	}
	sort.Slice(run.Episodes, func(i, j int) bool {
		return run.Episodes[i].Number < run.Episodes[j].Number
	})
	if _, locked := sizes[lockFile]; locked {
		run.Recording = held(filepath.Join(path, lockFile))
		run.Unfinished = !run.Recording
	}
	return run, nil
}

// readEpisode reads one episode file of the run in dir. sizes has the size of
// every file there.
func readEpisode(dir string, number int, sizes map[string]int64) (*Episode, error) {
	path := filepath.Join(dir, fmt.Sprintf("episode_%d.json", number))
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var file episodeFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	episode := &Episode{
		Number:   number,
		Task:     file.Task,
		Reason:   file.Reason,
		Action:   file.Action,
		Goal:     file.Goal,
		Result:   file.Result,
		Start:    file.Start,
		Status:   file.Status,
		Files:    file.Files,
		Lost:     file.LostFiles,
		SentOnce: file.SentOnce,
		Asked:    file.Topics,
		dir:      dir,
	}
	if file.End != nil {
		episode.End = *file.End
	}
	for _, name := range episode.files() {
		size, there := sizes[name]
		if !there {
			episode.Missing = append(episode.Missing, name)
		}
		episode.Size += size
	}
	return episode, nil
}

// files are all the files an episode names.
func (e *Episode) files() []string {
	if e.SentOnce == "" {
		return e.Files
	}
	return append(append([]string{}, e.Files...), e.SentOnce)
}

// held reports whether a recipe holds the lock file at path. A recipe locks it
// for itself alone, so a lock shared with other readers is refused while it
// does.
func held(path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	err = syscall.Flock(int(file.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	return errors.Is(err, syscall.EWOULDBLOCK)
}
