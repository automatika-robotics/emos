package recordings

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
	"time"
)

// began is when the episodes of the tests start.
var began = time.Date(2026, 12, 30, 18, 15, 0, 0, time.UTC)

// writeEpisode writes an episode file as Sugarcoat does, lasting seconds from
// began, or still open when seconds is 0.
func writeEpisode(t *testing.T, run string, number int, seconds float64, fields map[string]any) {
	t.Helper()
	content := map[string]any{
		"task":   "Pick up the cube",
		"start":  began.Format(time.RFC3339Nano),
		"end":    nil,
		"status": "recording",
		"files":  []string{},
	}
	if seconds > 0 {
		content["end"] = began.Add(time.Duration(seconds * float64(time.Second))).Format(time.RFC3339Nano)
		content["status"] = "saved"
	}
	for key, value := range fields {
		content[key] = value
	}
	data, err := json.Marshal(content)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(run, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run, fmt.Sprintf("episode_%d.json", number)), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeFile writes a file of that many bytes into a run.
func writeFile(t *testing.T, run, name string, size int) {
	t.Helper()
	if err := os.MkdirAll(run, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run, name), make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestListGivesTheRunsNewestFirstWithTheirEpisodesByNumber(t *testing.T) {
	dir := t.TempDir()
	older, newer := filepath.Join(dir, "patrol_20261229_090000"), filepath.Join(dir, "pick_20261230_181500")
	writeEpisode(t, older, 1, 5, map[string]any{"start": began.Add(-24 * time.Hour).Format(time.RFC3339Nano)})
	for _, number := range []int{10, 2, 1} {
		writeEpisode(t, newer, number, 5, nil)
	}
	// Neither is a run: a folder without an episode, and a file.
	if err := os.Mkdir(filepath.Join(dir, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "notes.txt", 10)

	runs, err := List(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || runs[0].Name != "pick_20261230_181500" || runs[1].Name != "patrol_20261229_090000" {
		t.Fatalf("runs = %+v, want the newer run, then the older", runs)
	}
	var numbers []int
	for _, episode := range runs[0].Episodes {
		numbers = append(numbers, episode.Number)
	}
	if want := []int{1, 2, 10}; !reflect.DeepEqual(numbers, want) {
		t.Errorf("episodes = %v, want %v", numbers, want)
	}
}

func TestListOfAFolderThatIsNotThereIsEmpty(t *testing.T) {
	runs, err := List(filepath.Join(t.TempDir(), "recordings"))
	if err != nil || len(runs) != 0 {
		t.Errorf("runs = %v, err = %v; want none, and no error", runs, err)
	}
}

func TestAnEpisodeIsReadAsItsFileDescribesIt(t *testing.T) {
	dir := t.TempDir()
	run := filepath.Join(dir, "pick_20261230_181500")
	writeEpisode(t, run, 1, 9.5, map[string]any{"files": []string{"state_0.mcap", "sensors_0.mcap"}, "sent_once": "sent_once_0.mcap"})
	writeEpisode(t, run, 2, 4, map[string]any{"task": nil, "reason": "Person seen", "status": "cut_short"})
	writeEpisode(t, run, 3, 0, map[string]any{"task": nil, "action": "/move_to", "goal": map[string]any{"x": 1.5}, "result": "succeeded"})
	writeFile(t, run, "state_0.mcap", 1000)
	writeFile(t, run, "sensors_0.mcap", 30000)
	writeFile(t, run, "sent_once_0.mcap", 500)

	found, err := Find(dir, "pick_20261230_181500")
	if err != nil {
		t.Fatal(err)
	}
	first, second, third := found.Episodes[0], found.Episodes[1], found.Episodes[2]
	if first.Task != "Pick up the cube" || first.What() != "Pick up the cube" || first.Status != "saved" {
		t.Errorf("first = %+v, want the saved episode of the task", first)
	}
	if !first.Start.Equal(began) || first.End.Sub(first.Start) != 9500*time.Millisecond {
		t.Errorf("first runs from %v to %v, want 9.5 s from %v", first.Start, first.End, began)
	}
	if first.Size != 31500 || first.SentOnce != "sent_once_0.mcap" || len(first.Missing) != 0 {
		t.Errorf("first = %+v, want 31500 bytes with what was sent once, and nothing missing", first)
	}
	if second.What() != "Person seen" || second.Status != "cut_short" {
		t.Errorf("second = %+v, want the cut short episode of the event", second)
	}
	if third.What() != "/move_to" || string(third.Goal) != `{"x":1.5}` || third.Result != "succeeded" || !third.End.IsZero() {
		t.Errorf("third = %+v, want the open episode of the action goal", third)
	}
	if found.Size <= 31500 {
		t.Errorf("run size = %d, want the data files and the episode files", found.Size)
	}
}

func TestAnEpisodeNamesItsMissingAndItsLostFiles(t *testing.T) {
	dir := t.TempDir()
	run := filepath.Join(dir, "pick_20261230_181500")
	writeEpisode(t, run, 1, 5, map[string]any{
		"status":     "incomplete",
		"files":      []string{"state_0.mcap", "state_1.mcap"},
		"lost_files": []string{"sensors_0.mcap"},
		"sent_once":  "sent_once_0.mcap",
	})
	writeFile(t, run, "state_0.mcap", 1000)

	found, err := Find(dir, "pick_20261230_181500")
	if err != nil {
		t.Fatal(err)
	}
	episode := found.Episodes[0]
	if want := []string{"state_1.mcap", "sent_once_0.mcap"}; !reflect.DeepEqual(episode.Missing, want) {
		t.Errorf("missing = %v, want %v", episode.Missing, want)
	}
	if want := []string{"sensors_0.mcap"}; !reflect.DeepEqual(episode.Lost, want) {
		t.Errorf("lost = %v, want %v", episode.Lost, want)
	}
}

func TestARunTellsARecordingRecipeFromAKilledOne(t *testing.T) {
	dir := t.TempDir()
	done, running, killed := filepath.Join(dir, "a_done"), filepath.Join(dir, "b_running"), filepath.Join(dir, "c_killed")
	writeEpisode(t, done, 1, 5, nil)
	writeEpisode(t, running, 1, 0, nil)
	writeEpisode(t, killed, 1, 0, nil)
	writeFile(t, running, lockFile, 0)
	writeFile(t, killed, lockFile, 0)
	// Hold the lock as a recipe does while it records an episode.
	lock, err := os.Open(filepath.Join(running, lockFile))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	for name, want := range map[string][2]bool{"a_done": {false, false}, "b_running": {true, false}, "c_killed": {false, true}} {
		run, err := Find(dir, name)
		if err != nil {
			t.Fatal(err)
		}
		if got := [2]bool{run.Recording, run.Unfinished}; got != want {
			t.Errorf("%s: recording, unfinished = %v, want %v", name, got, want)
		}
	}
	// The recipe can still take its lock, so reading the list held nothing.
	again, err := os.Open(filepath.Join(killed, lockFile))
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if err := syscall.Flock(int(again.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Errorf("the lock of the killed run is still held after the list: %v", err)
	}
}

func TestOnlyARunAndAnEpisodeThatExistAreFound(t *testing.T) {
	dir := t.TempDir()
	recordings := filepath.Join(dir, "recordings")
	writeEpisode(t, filepath.Join(recordings, "pick_20261230_181500"), 1, 5, nil)
	// A run next to the recordings, that no name may reach.
	writeEpisode(t, filepath.Join(dir, "other"), 1, 5, nil)
	// Neither is a run: a folder without an episode, and a file.
	if err := os.Mkdir(filepath.Join(recordings, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, recordings, "notes.txt", 10)

	refused := []string{
		"nothing", "empty", "notes.txt", "", ".", "../other", filepath.Join(dir, "other"), "pick_20261230_181500/..",
		"./pick_20261230_181500", "nested/pick_20261230_181500", filepath.Join(recordings, "pick_20261230_181500"),
	}
	for _, name := range refused {
		var missing *ErrNoSuchRun
		if _, err := Find(recordings, name); !errors.As(err, &missing) {
			t.Errorf("Find(%q) = %v, want no such run", name, err)
		}
	}
	run, err := Find(recordings, "pick_20261230_181500")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.Episode(1); err != nil {
		t.Errorf("episode 1: %v", err)
	}
	var missing *ErrNoSuchEpisode
	if _, err := run.Episode(2); !errors.As(err, &missing) {
		t.Errorf("episode 2: %v, want no such episode", err)
	}
}
