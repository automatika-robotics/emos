package recordings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/foxglove/mcap/go/mcap"
)

// stream is a topic with the times its messages arrived, in seconds from began.
type stream struct {
	topic   string
	kind    string
	arrived []float64
}

// every gives the arrival times of a steady stream, from first up to last.
func every(step, first, last float64) []float64 {
	var arrived []float64
	for i := 0; first+float64(i)*step <= last+1e-9; i++ {
		arrived = append(arrived, first+float64(i)*step)
	}
	return arrived
}

// writeMCAP writes a recorder's file with those streams into a run, in chunks
// small enough to have several of them.
func writeMCAP(t *testing.T, run, name string, streams ...stream) {
	t.Helper()
	writeMessages(t, run, name, func(stream, int) []byte { return make([]byte, 64) }, streams...)
}

// writeMessages is writeMCAP with what each message holds: data gives the nth
// message of a stream.
func writeMessages(t *testing.T, run, name string, data func(s stream, n int) []byte, streams ...stream) {
	t.Helper()
	if err := os.MkdirAll(run, 0o755); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(run, name))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	writer, err := mcap.NewWriter(file, &mcap.WriterOptions{Chunked: true, ChunkSize: 512, Compression: mcap.CompressionNone})
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteHeader(&mcap.Header{Profile: "ros2", Library: "test"}); err != nil {
		t.Fatal(err)
	}
	for i, s := range streams {
		id := uint16(i + 1)
		if err := writer.WriteSchema(&mcap.Schema{ID: id, Name: s.kind, Encoding: "ros2msg"}); err != nil {
			t.Fatal(err)
		}
		if err := writer.WriteChannel(&mcap.Channel{ID: id, SchemaID: id, Topic: s.topic, MessageEncoding: "cdr"}); err != nil {
			t.Fatal(err)
		}
	}
	for i, s := range streams {
		for n, seconds := range s.arrived {
			stamp := uint64(began.Add(time.Duration(seconds * float64(time.Second))).UnixNano())
			message := &mcap.Message{ChannelID: uint16(i + 1), Sequence: uint32(n), LogTime: stamp, PublishTime: stamp, Data: data(s, n)}
			if err := writer.WriteMessage(message); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
}

// topicsOf reads the topics of an episode of the run in dir, by name.
func topicsOf(t *testing.T, dir, run string, number int) map[string]Topic {
	t.Helper()
	found, err := Find(dir, run)
	if err != nil {
		t.Fatal(err)
	}
	episode, err := found.Episode(number)
	if err != nil {
		t.Fatal(err)
	}
	topics, err := episode.Topics()
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Topic{}
	for _, topic := range topics {
		byName[topic.Name] = topic
	}
	return byName
}

func TestTopicsCountsTheMessagesThatArrivedDuringTheEpisode(t *testing.T) {
	dir := t.TempDir()
	run := filepath.Join(dir, "pick_20261230_181500")
	// The files hold 2 s before the episode and 3 s after its 10 s.
	writeMCAP(t, run, "state_0.mcap",
		stream{"/joint_states", "sensor_msgs/msg/JointState", every(0.01, -2, 4.995)},
		stream{tickTopic, "std_msgs/msg/Empty", every(1, -2, 4)})
	writeMCAP(t, run, "state_1.mcap",
		stream{"/joint_states", "sensor_msgs/msg/JointState", every(0.01, 5, 13)},
		stream{tickTopic, "std_msgs/msg/Empty", every(1, 5, 13)})
	writeMCAP(t, run, "sensors_0.mcap",
		stream{"/camera/compressed", "sensor_msgs/msg/CompressedImage", every(0.1, 1, 9)},
		stream{tickTopic, "std_msgs/msg/Empty", every(1, -2, 13)})
	writeEpisode(t, run, 1, 10, map[string]any{"files": []string{"state_0.mcap", "sensors_0.mcap", "state_1.mcap"}})

	topics := topicsOf(t, dir, "pick_20261230_181500", 1)
	if len(topics) != 2 {
		t.Fatalf("topics = %v, want the two of the recipe, without the recorders' tick", topics)
	}
	joints := topics["/joint_states"]
	if joints.Messages != 1001 || joints.Type != "sensor_msgs/msg/JointState" {
		t.Errorf("joints = %+v, want the 1001 messages of the 10 s", joints)
	}
	if joints.Rate < 99.9 || joints.Rate > 100.1 || joints.Steady != 1001 {
		t.Errorf("joints: rate %.2f, steady %d; want 100 a second and 1001", joints.Rate, joints.Steady)
	}
	camera := topics["/camera/compressed"]
	if camera.Messages != 81 || camera.Steady != 81 {
		t.Errorf("camera = %+v, want 81 messages, and 81 if steady: counted from its first to its last", camera)
	}
	if first, last := camera.First.Sub(began), camera.Last.Sub(began); first != time.Second || last.Round(time.Millisecond) != 9*time.Second {
		t.Errorf("camera: first at %v, last at %v; want 1 s and 9 s", first, last)
	}
}

func TestTopicsShowsWhatAStreamLost(t *testing.T) {
	dir := t.TempDir()
	run := filepath.Join(dir, "pick_20261230_181500")
	// A stream of 100 a second that was silent from 4 s to 4.5 s.
	arrived := append(every(0.01, 0, 4), every(0.01, 4.5, 10)...)
	writeMCAP(t, run, "state_0.mcap", stream{"/joint_states", "sensor_msgs/msg/JointState", arrived})
	writeEpisode(t, run, 1, 10, map[string]any{"files": []string{"state_0.mcap"}})

	joints := topicsOf(t, dir, "pick_20261230_181500", 1)["/joint_states"]
	if joints.Messages != 952 || joints.Steady != 1001 {
		t.Errorf("joints: %d messages, %d if steady; want 952 of 1001", joints.Messages, joints.Steady)
	}
	if gap := joints.LongestGap.Round(time.Millisecond); gap != 500*time.Millisecond {
		t.Errorf("longest gap = %v, want 500 ms", gap)
	}
}

func TestTopicsOfEpisodesThatShareAFile(t *testing.T) {
	dir := t.TempDir()
	run := filepath.Join(dir, "pick_20261230_181500")
	writeMCAP(t, run, "state_0.mcap", stream{"/joint_states", "sensor_msgs/msg/JointState", every(0.1, 0, 9.9)})
	writeEpisode(t, run, 1, 4, map[string]any{"files": []string{"state_0.mcap"}})
	writeEpisode(t, run, 2, 0, map[string]any{
		"start": began.Add(6 * time.Second).Format(time.RFC3339Nano),
		"files": []string{"state_0.mcap"},
	})

	if first := topicsOf(t, dir, "pick_20261230_181500", 1)["/joint_states"]; first.Messages != 41 {
		t.Errorf("first episode: %d messages, want the 41 of its 4 s", first.Messages)
	}
	// An episode that is still recorded has what arrived since its start.
	if second := topicsOf(t, dir, "pick_20261230_181500", 2)["/joint_states"]; second.Messages != 40 {
		t.Errorf("second episode: %d messages, want the 40 since its start", second.Messages)
	}
}

func TestTopicsTellsASilentTopicFromOneThatWasSentOnce(t *testing.T) {
	dir := t.TempDir()
	run := filepath.Join(dir, "patrol_20261230_181500")
	writeMCAP(t, run, "state_0.mcap",
		stream{"/odom", "nav_msgs/msg/Odometry", every(0.1, 0, 5)},
		stream{"/map", "nav_msgs/msg/OccupancyGrid", nil},
		stream{"/scan", "sensor_msgs/msg/LaserScan", nil},
		stream{"/goal", "geometry_msgs/msg/PoseStamped", []float64{2}})
	writeMCAP(t, run, "sent_once_0.mcap", stream{"/map", "nav_msgs/msg/OccupancyGrid", []float64{-60}})
	writeEpisode(t, run, 1, 5, map[string]any{"files": []string{"state_0.mcap"}, "sent_once": "sent_once_0.mcap"})

	topics := topicsOf(t, dir, "patrol_20261230_181500", 1)
	if grid := topics["/map"]; grid.Messages != 0 || !grid.SentOnce {
		t.Errorf("map = %+v, want no message during the episode, and sent once before it", grid)
	}
	if scan, known := topics["/scan"]; !known || scan.Messages != 0 || scan.SentOnce {
		t.Errorf("scan = %+v (known %v), want a topic without a message", scan, known)
	}
	// One message is too few to take a rate from.
	if goal := topics["/goal"]; goal.Messages != 1 || goal.Rate != 0 || goal.Steady != 0 {
		t.Errorf("goal = %+v, want one message and no rate", goal)
	}
}

func TestTopicsNamesATopicOfTheRecipeThatNoFileHolds(t *testing.T) {
	dir := t.TempDir()
	run := filepath.Join(dir, "patrol_20261230_181500")
	writeMCAP(t, run, "state_0.mcap", stream{"/odom", "nav_msgs/msg/Odometry", every(0.1, 0, 5)})
	asked := []string{"/odom", "/camera/image_raw"}
	writeEpisode(t, run, 1, 5, map[string]any{"files": []string{"state_0.mcap"}, "topics": asked})
	// The file of the second episode is not on disk yet.
	writeEpisode(t, run, 2, 0, map[string]any{"files": []string{"state_1.mcap"}, "topics": asked})

	topics := topicsOf(t, dir, "patrol_20261230_181500", 1)
	if len(topics) != 2 || topics["/odom"].Messages != 51 {
		t.Errorf("topics = %+v, want the two of the recipe, with 51 messages of the odometry", topics)
	}
	if camera, known := topics["/camera/image_raw"]; !known || camera.Messages != 0 || camera.Type != "" {
		t.Errorf("camera = %+v (known %v), want a topic without a type and a message", camera, known)
	}
	if open := topicsOf(t, dir, "patrol_20261230_181500", 2); len(open) != 0 {
		t.Errorf("topics of an episode without a file = %+v, want none", open)
	}
}

func TestTopicsLeavesOutAMissingFileAndNamesOneItCannotRead(t *testing.T) {
	dir := t.TempDir()
	run := filepath.Join(dir, "pick_20261230_181500")
	writeMCAP(t, run, "state_0.mcap", stream{"/joint_states", "sensor_msgs/msg/JointState", every(0.1, 0, 5)})
	writeEpisode(t, run, 1, 5, map[string]any{"files": []string{"state_0.mcap", "state_1.mcap"}})
	if joints := topicsOf(t, dir, "pick_20261230_181500", 1)["/joint_states"]; joints.Messages != 51 {
		t.Errorf("%d messages, want the 51 of the file that is there", joints.Messages)
	}

	writeFile(t, run, "state_1.mcap", 100)
	found, err := Find(dir, "pick_20261230_181500")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := found.Episodes[0].Topics(); err == nil || !strings.Contains(err.Error(), "state_1.mcap") {
		t.Errorf("err = %v, want one that names the file that is no recording", err)
	}
}
