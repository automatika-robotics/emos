package server

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/foxglove/mcap/go/mcap"

	"github.com/automatika-robotics/emos-cli/internal/config"
)

// recorded is when the episodes of the tests start.
var recorded = time.Date(2026, 12, 30, 18, 15, 0, 0, time.UTC)

// newRecordingsServer returns a test server with a recordings folder of its
// own, and that folder.
func newRecordingsServer(t *testing.T, bypassAuth bool) (*Server, string) {
	t.Helper()
	s := newTestServer(t, bypassAuth)
	orig := config.RecordingsDir
	config.RecordingsDir = filepath.Join(config.HomeDir, "emos", "recordings")
	t.Cleanup(func() { config.RecordingsDir = orig })
	return s, config.RecordingsDir
}

// addEpisode writes an episode file as Sugarcoat does, lasting seconds from
// after seconds past recorded, or still open when it lasts 0.
func addEpisode(t *testing.T, run string, number int, after, lasting float64, fields map[string]any) {
	t.Helper()
	start := recorded.Add(time.Duration(after * float64(time.Second)))
	content := map[string]any{
		"task":   "Pick up the cube",
		"start":  start.Format(time.RFC3339Nano),
		"end":    nil,
		"status": "recording",
		"files":  []string{},
	}
	if lasting > 0 {
		content["end"] = start.Add(time.Duration(lasting * float64(time.Second))).Format(time.RFC3339Nano)
		content["status"] = "saved"
	}
	for key, value := range fields {
		content[key] = value
	}
	data, err := json.Marshal(content)
	must(t, err)
	must(t, os.MkdirAll(run, 0o755))
	must(t, os.WriteFile(filepath.Join(run, fmt.Sprintf("episode_%d.json", number)), data, 0o644))
}

// cameraPicture is the JPEG file a camera of the tests sends.
func cameraPicture(t *testing.T) []byte {
	t.Helper()
	var file bytes.Buffer
	must(t, jpeg.Encode(&file, image.NewGray(image.Rect(0, 0, 16, 8)), nil))
	return file.Bytes()
}

// addCameraFile writes a recorder's file into a run: a picture on each of
// the camera topics every second for 10 s from recorded, and joint states.
func addCameraFile(t *testing.T, run, name string, cameras ...string) {
	t.Helper()
	must(t, os.MkdirAll(run, 0o755))
	file, err := os.Create(filepath.Join(run, name))
	must(t, err)
	defer file.Close()
	writer, err := mcap.NewWriter(file, &mcap.WriterOptions{Chunked: true, Compression: mcap.CompressionNone})
	must(t, err)
	must(t, writer.WriteHeader(&mcap.Header{Profile: "ros2"}))
	// Write a sensor_msgs/CompressedImage: a header, the format, the picture
	picture := cameraPicture(t)
	message := []byte{0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 5, 0, 0, 0, 'j', 'p', 'e', 'g', 0, 0, 0, 0}
	message = append(binary.LittleEndian.AppendUint32(message, uint32(len(picture))), picture...)
	topics := append([]string{"/joint_states"}, cameras...)
	for i, topic := range topics {
		id, kind := uint16(i+1), "sensor_msgs/msg/CompressedImage"
		if i == 0 {
			kind = "sensor_msgs/msg/JointState"
		}
		must(t, writer.WriteSchema(&mcap.Schema{ID: id, Name: kind, Encoding: "ros2msg"}))
		must(t, writer.WriteChannel(&mcap.Channel{ID: id, SchemaID: id, Topic: topic, MessageEncoding: "cdr"}))
	}
	for second := 0; second <= 10; second++ {
		stamp := uint64(recorded.Add(time.Duration(second) * time.Second).UnixNano())
		for i := range topics {
			must(t, writer.WriteMessage(&mcap.Message{ChannelID: uint16(i + 1), LogTime: stamp, PublishTime: stamp, Data: message}))
		}
	}
	must(t, writer.Close())
}

// sugarcoatTool puts an EMOS install in place whose recordings tool is the
// shell script given, and returns what the tool was asked to do so far.
func sugarcoatTool(t *testing.T, s *Server, script string) func() string {
	t.Helper()
	pixiInstall(t, s, "")
	asked := filepath.Join(t.TempDir(), "asked")
	bin := t.TempDir()
	// ros2 run <pkg> <exe> <args...>
	must(t, os.WriteFile(filepath.Join(bin, "ros2"), []byte("#!/bin/sh\necho \"$@\" >> "+asked+"\n"+script+"\n"), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() string {
		data, _ := os.ReadFile(asked)
		return string(data)
	}
}

func TestRecordingsListsTheRunsNewestFirst(t *testing.T) {
	s, dir := newRecordingsServer(t, true)

	// No recording was made yet: the folder is not there.
	rec := get(t, s, "/recordings")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"runs":[]`) {
		t.Fatalf("GET /recordings without a folder = %d: %s", rec.Code, rec.Body.String())
	}

	older, newer := filepath.Join(dir, "patrol_20261229_090000"), filepath.Join(dir, "pick_20261230_181500")
	addEpisode(t, older, 1, -24*3600, 30, map[string]any{"task": "", "reason": "person seen"})
	must(t, os.WriteFile(filepath.Join(older, "state_0.mcap"), make([]byte, 1000), 0o644))
	addEpisode(t, newer, 1, 0, 10, nil)
	addEpisode(t, newer, 2, 20, 5, nil)
	// A killed recipe left its third episode open, and its lock behind.
	addEpisode(t, newer, 3, 40, 0, nil)
	must(t, os.WriteFile(filepath.Join(newer, "recording.lock"), nil, 0o644))

	rec = get(t, s, "/recordings")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /recordings = %d: %s", rec.Code, rec.Body.String())
	}
	var view RecordingsView
	jsonBody(t, rec, &view)
	if len(view.Runs) != 2 || view.Runs[0].Name != "pick_20261230_181500" || view.Runs[1].Name != "patrol_20261229_090000" {
		t.Fatalf("runs = %+v, want the newer run, then the older", view.Runs)
	}
	pick := view.Runs[0]
	if pick.EpisodeCount != 3 || pick.LengthS != 15 || !pick.Start.Equal(recorded) || !pick.Unfinished || pick.Recording {
		t.Errorf("run = %+v, want 3 episodes, the 15 s of the two that ended, and left unfinished", pick)
	}
	if !view.Unfinished || view.Path != dir || view.Bytes <= 1000 || view.FreeBytes == 0 {
		t.Errorf("view = %+v, want something to repair, the folder, what it takes and what is free", view)
	}
}

func TestARecordedRunShowsItsEpisodesAndAnEpisodeItsTopics(t *testing.T) {
	s, dir := newRecordingsServer(t, true)
	// A recipe's name can hold a space.
	run := filepath.Join(dir, "pick and place_20261230_181500")
	addCameraFile(t, run, "sensors_0.mcap", "/wrist/compressed")
	addEpisode(t, run, 1, 2, 6, map[string]any{"files": []string{"sensors_0.mcap", "sensors_1.mcap"}, "lost_files": []string{"sensors_2.mcap"}})
	addEpisode(t, run, 2, 9, 0, map[string]any{
		"task": "", "action": "/pick", "goal": map[string]any{"object": "cube"}, "files": []string{"sensors_0.mcap"},
	})
	path := "/recordings/" + url.PathEscape("pick and place_20261230_181500")

	rec := get(t, s, path)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET run = %d: %s", rec.Code, rec.Body.String())
	}
	var detail RecordedRunDetail
	jsonBody(t, rec, &detail)
	if detail.Name != "pick and place_20261230_181500" || detail.Path != run || len(detail.Episodes) != 2 {
		t.Fatalf("run = %+v, want its name, its folder and two episodes", detail)
	}
	first, second := detail.Episodes[0], detail.Episodes[1]
	if first.Task != "Pick up the cube" || first.End == nil || first.End.Sub(first.Start) != 6*time.Second || first.Status != "saved" {
		t.Errorf("first episode = %+v, want the task and its 6 s", first)
	}
	if second.Action != "/pick" || second.Task != "" || second.End != nil || second.Status != "recording" {
		t.Errorf("second episode = %+v, want the action and no end", second)
	}

	rec = get(t, s, path+"/episodes/1")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET episode = %d: %s", rec.Code, rec.Body.String())
	}
	var episode EpisodeDetail
	jsonBody(t, rec, &episode)
	if !slices.Equal(episode.Missing, []string{"sensors_1.mcap"}) || !slices.Equal(episode.Lost, []string{"sensors_2.mcap"}) {
		t.Errorf("missing %v, lost %v; want the file that is not there, and the one the recorder lost", episode.Missing, episode.Lost)
	}
	if len(episode.Topics) != 2 {
		t.Fatalf("topics = %+v, want the joints and the camera", episode.Topics)
	}
	for _, topic := range episode.Topics {
		// Messages came every second, and the episode is from 2 s to 8 s.
		if topic.Messages != 7 || topic.Rate != 1 || topic.Steady != 7 || topic.First == nil || !topic.First.Equal(first.Start) {
			t.Errorf("topic = %+v, want the 7 messages of the episode, one a second", topic)
		}
		if topic.Camera != (topic.Name == "/wrist/compressed") {
			t.Errorf("topic %s: camera = %v", topic.Name, topic.Camera)
		}
	}
	rec = get(t, s, path+"/episodes/2")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"goal":{"object":"cube"}`) {
		t.Errorf("GET episode of an action = %d: %s, want its goal", rec.Code, rec.Body.String())
	}

	for _, unknown := range []string{"/recordings/nope", path + "/episodes/7", path + "/episodes/first", path + "/episodes/7/picture"} {
		if rec := get(t, s, unknown); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", unknown, rec.Code)
		}
	}
	// A file that is no recording is named, and the run still lists.
	must(t, os.WriteFile(filepath.Join(run, "sensors_1.mcap"), make([]byte, 100), 0o644))
	if rec := get(t, s, path+"/episodes/1"); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "sensors_1.mcap") {
		t.Errorf("GET episode with a broken file = %d: %s, want 422 that names the file", rec.Code, rec.Body.String())
	}
	if rec := get(t, s, path); rec.Code != http.StatusOK {
		t.Errorf("GET run with a broken file = %d, want 200", rec.Code)
	}
}

func TestARecordingPictureIsTheCamerasOwnFile(t *testing.T) {
	s, dir := newRecordingsServer(t, true)
	run := filepath.Join(dir, "pick_20261230_181500")
	addCameraFile(t, run, "sensors_0.mcap", "/wrist/compressed", "/overhead/compressed")
	// The first episode ended before a picture came.
	addEpisode(t, run, 1, -5, 2, map[string]any{"files": []string{"sensors_0.mcap"}})
	addEpisode(t, run, 2, 2, 6, map[string]any{"files": []string{"sensors_0.mcap"}})
	bare := filepath.Join(dir, "patrol_20261230_181500")
	addCameraFile(t, bare, "state_0.mcap")
	addEpisode(t, bare, 1, 0, 6, map[string]any{"files": []string{"state_0.mcap"}})

	for _, path := range []string{
		"/recordings/pick_20261230_181500/episodes/2/picture",
		"/recordings/pick_20261230_181500/episodes/2/picture?topic=" + url.QueryEscape("/wrist/compressed"),
		"/recordings/pick_20261230_181500/picture",
	} {
		rec := get(t, s, path)
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/jpeg" {
			t.Fatalf("GET %s = %d (%s): %s", path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
		}
		if !bytes.Equal(rec.Body.Bytes(), cameraPicture(t)) {
			t.Errorf("GET %s: the body is not the picture the camera sent", path)
		}
		// The picture of the middle of the episode, which is at 5 s.
		if got, want := rec.Header().Get("Last-Modified"), recorded.Add(5*time.Second).Format(http.TimeFormat); got != want {
			t.Errorf("GET %s: picture of %s, want the one of %s", path, got, want)
		}
		// A browser that has the picture is not sent it again.
		again := httptest.NewRequest(http.MethodGet, "/api/v1"+path, nil)
		again.Header.Set("If-Modified-Since", rec.Header().Get("Last-Modified"))
		if rec := httpServe(t, s, again); rec.Code != http.StatusNotModified {
			t.Errorf("GET %s again = %d, want 304", path, rec.Code)
		}
	}

	// No picture is no error: many recordings have no camera.
	for _, path := range []string{
		"/recordings/pick_20261230_181500/episodes/1/picture",
		"/recordings/pick_20261230_181500/episodes/2/picture?topic=/joint_states",
		"/recordings/patrol_20261230_181500/episodes/1/picture",
		"/recordings/patrol_20261230_181500/picture",
	} {
		if rec := get(t, s, path); rec.Code != http.StatusNoContent {
			t.Errorf("GET %s = %d: %s, want 204", path, rec.Code, rec.Body.String())
		}
	}
}

func TestARecordingDownloadIsAZipOfTheRunOrOfOneEpisode(t *testing.T) {
	s, dir := newRecordingsServer(t, true)
	run := filepath.Join(dir, "pick_20261230_181500")
	addCameraFile(t, run, "sensors_0.mcap", "/wrist/compressed")
	addCameraFile(t, run, "sensors_1.mcap", "/wrist/compressed")
	must(t, os.WriteFile(filepath.Join(run, "sent_once_0.mcap"), make([]byte, 300), 0o644))
	addEpisode(t, run, 1, 0, 5, map[string]any{"files": []string{"sensors_0.mcap", "gone.mcap"}, "sent_once": "sent_once_0.mcap"})
	addEpisode(t, run, 2, 6, 4, map[string]any{"files": []string{"sensors_0.mcap", "sensors_1.mcap"}})

	// packed reads a download: the name the browser saves it under, and its
	// files with how each is packed.
	packed := func(path string) (string, map[string]uint16) {
		t.Helper()
		rec := get(t, s, path)
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/zip" {
			t.Fatalf("GET %s = %d (%s): %s", path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
		}
		body := rec.Body.Bytes()
		archive, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
		must(t, err)
		files := map[string]uint16{}
		for _, file := range archive.File {
			files[file.Name] = file.Method
			content, err := file.Open()
			must(t, err)
			var held bytes.Buffer
			_, err = held.ReadFrom(content)
			must(t, err)
			onDisk, err := os.ReadFile(filepath.Join(dir, file.Name))
			must(t, err)
			if !bytes.Equal(held.Bytes(), onDisk) {
				t.Errorf("GET %s: %s is not the file on disk", path, file.Name)
			}
		}
		return rec.Header().Get("Content-Disposition"), files
	}

	name, files := packed("/recordings/pick_20261230_181500/archive")
	if !strings.Contains(name, "pick_20261230_181500.zip") {
		t.Errorf("the run is saved as %q", name)
	}
	if len(files) != 5 || files["pick_20261230_181500/sensors_1.mcap"] != zip.Store || files["pick_20261230_181500/episode_2.json"] != zip.Deflate {
		t.Errorf("the run's zip holds %v, want its five files, with the recorded data stored as it is", files)
	}
	name, files = packed("/recordings/pick_20261230_181500/episodes/1/archive")
	if !strings.Contains(name, "pick_20261230_181500_episode_1.zip") {
		t.Errorf("the episode is saved as %q", name)
	}
	_, json := files["pick_20261230_181500/episode_1.json"]
	_, data := files["pick_20261230_181500/sensors_0.mcap"]
	_, sentOnce := files["pick_20261230_181500/sent_once_0.mcap"]
	if len(files) != 3 || !json || !data || !sentOnce {
		t.Errorf("the episode's zip holds %v, want its own file, its data and what was sent once", files)
	}

	// What a killed recipe left open is repaired first.
	addEpisode(t, run, 3, 20, 0, nil)
	must(t, os.WriteFile(filepath.Join(run, "recording.lock"), nil, 0o644))
	for path, want := range map[string]int{
		"/recordings/pick_20261230_181500/archive":            http.StatusConflict,
		"/recordings/pick_20261230_181500/episodes/3/archive": http.StatusConflict,
		"/recordings/pick_20261230_181500/episodes/2/archive": http.StatusOK,
	} {
		rec := get(t, s, path)
		if rec.Code != want || (want == http.StatusConflict && !strings.Contains(rec.Body.String(), "Repair the recordings")) {
			t.Errorf("GET %s = %d: %.200s, want %d", path, rec.Code, rec.Body.String(), want)
		}
	}
	// While a recipe records, the download waits for the episode.
	lock, err := os.Open(filepath.Join(run, "recording.lock"))
	must(t, err)
	defer lock.Close()
	must(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX))
	if rec := get(t, s, "/recordings/pick_20261230_181500/archive"); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "still recording") {
		t.Errorf("GET archive of a run being recorded = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestARecordingDownloadNeedsATicket(t *testing.T) {
	s, dir := newRecordingsServer(t, false)
	addEpisode(t, filepath.Join(dir, "pick_20261230_181500"), 1, 0, 5, nil)
	for _, path := range []string{"/recordings/pick_20261230_181500/archive", "/recordings/pick_20261230_181500/episodes/1/archive"} {
		if rec := get(t, s, path); rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s without a ticket = %d, want 401", path, rec.Code)
		}
		ticket, _, err := s.sseTickets.Issue("")
		must(t, err)
		if rec := get(t, s, path+"?ticket="+ticket); rec.Code != http.StatusOK {
			t.Errorf("GET %s with a ticket = %d: %s", path, rec.Code, rec.Body.String())
		}
	}
	// Everything else about the recordings needs the token.
	for _, path := range []string{"/recordings", "/recordings/pick_20261230_181500", "/recordings/pick_20261230_181500/picture", "/recordings/pick_20261230_181500/episodes/1"} {
		if rec := get(t, s, path); rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s without a token = %d, want 401", path, rec.Code)
		}
	}
	if !isUntimed(httptest.NewRequest(http.MethodGet, "/api/v1/recordings/pick_20261230_181500/episodes/1/archive", nil)) {
		t.Error("a download must take as long as it needs")
	}
	if isUntimed(httptest.NewRequest(http.MethodGet, "/api/v1/recordings/pick_20261230_181500/episodes/1", nil)) {
		t.Error("only a download takes as long as it needs")
	}
}

func TestDeletingARecordingAsksSugarcoatsTool(t *testing.T) {
	s, dir := newRecordingsServer(t, true)
	run := filepath.Join(dir, "pick and place_20261230_181500")
	addEpisode(t, run, 1, 0, 5, nil)
	addEpisode(t, run, 2, 6, 0, nil)
	path := "/recordings/" + url.PathEscape("pick and place_20261230_181500")
	asked := sugarcoatTool(t, s, "")

	if rec := send(t, s, http.MethodDelete, path+"/episodes/1", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE episode = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := send(t, s, http.MethodDelete, path, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE run = %d: %s", rec.Code, rec.Body.String())
	}
	want := "run automatika_ros_sugar recordings rm pick and place_20261230_181500 1\n" +
		"run automatika_ros_sugar recordings rm pick and place_20261230_181500\n"
	if asked() != want {
		t.Errorf("the tool was asked %q, want %q", asked(), want)
	}
	for _, unknown := range []string{"/recordings/nope", path + "/episodes/7"} {
		if rec := send(t, s, http.MethodDelete, unknown, nil); rec.Code != http.StatusNotFound {
			t.Errorf("DELETE %s = %d, want 404", unknown, rec.Code)
		}
	}

	// A run that is being recorded is left alone, and the tool is not asked.
	must(t, os.WriteFile(filepath.Join(run, "recording.lock"), nil, 0o644))
	lock, err := os.Open(filepath.Join(run, "recording.lock"))
	must(t, err)
	defer lock.Close()
	must(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX))
	for _, recording := range []string{path, path + "/episodes/1"} {
		rec := send(t, s, http.MethodDelete, recording, nil)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Stop the recipe first") {
			t.Errorf("DELETE %s while it records = %d: %s, want 409", recording, rec.Code, rec.Body.String())
		}
	}
	if asked() != want {
		t.Errorf("the tool was asked about a run that is being recorded: %q", asked())
	}
}

func TestARecordingsToolThatRefusesSaysWhy(t *testing.T) {
	s, dir := newRecordingsServer(t, true)
	addEpisode(t, filepath.Join(dir, "pick_20261230_181500"), 1, 0, 5, nil)
	// ros2 run closes the output of a tool that failed with a line of its own.
	sugarcoatTool(t, s, `echo "An episode of run 'pick_20261230_181500' is being recorded" >&2
echo "[ros2run]: Process exited with failure 1" >&2; exit 1`)

	rec := send(t, s, http.MethodDelete, "/recordings/pick_20261230_181500", nil)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "is being recorded") {
		t.Errorf("DELETE the tool refuses = %d: %s, want 500 with the tool's reason", rec.Code, rec.Body.String())
	}
	rec = send(t, s, http.MethodPost, "/recordings/repair", nil)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "is being recorded") {
		t.Errorf("POST repair the tool fails = %d: %s, want 500 with the tool's reason", rec.Code, rec.Body.String())
	}

	// Without an install there is no tool to ask.
	s.cfg = &config.EMOSConfig{}
	rec = send(t, s, http.MethodPost, "/recordings/repair", nil)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("POST repair without an install = %d: %s, want 500", rec.Code, rec.Body.String())
	}
}

func TestRepairingTheRecordingsAnswersWithWhatTheToolClosed(t *testing.T) {
	s, _ := newRecordingsServer(t, true)
	asked := sugarcoatTool(t, s, `echo "pick_20261230_181500: closed 1 recording episodes"; echo "a warning of the tool" >&2`)

	rec := send(t, s, http.MethodPost, "/recordings/repair", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST repair = %d: %s", rec.Code, rec.Body.String())
	}
	var answer map[string]string
	jsonBody(t, rec, &answer)
	if answer["output"] != "pick_20261230_181500: closed 1 recording episodes" {
		t.Errorf("answer = %v, want the line the tool printed", answer)
	}
	if asked() != "run automatika_ros_sugar recordings repair\n" {
		t.Errorf("the tool was asked %q", asked())
	}
}
