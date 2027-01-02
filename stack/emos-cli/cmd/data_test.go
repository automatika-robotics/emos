package cmd

import (
	"reflect"
	"testing"
	"time"

	"github.com/automatika-robotics/emos-cli/internal/recordings"
)

func TestRunRowsShowOneRowForEachRun(t *testing.T) {
	start := time.Date(2026, 12, 30, 18, 15, 11, 0, time.Local)
	runs := []recordings.Run{
		{Name: "pick_20261230_181508", Size: 20_900_400, Recording: true, Episodes: []recordings.Episode{
			{Number: 1, Start: start, End: start.Add(9300 * time.Millisecond)},
			{Number: 2, Start: start.Add(time.Minute), End: start.Add(time.Minute + 20*time.Second)},
			{Number: 3, Start: start.Add(2 * time.Minute)},
		}},
		{Name: "patrol_20261229_090000", Size: 3_200_000_000, Episodes: []recordings.Episode{
			{Number: 1, Start: start.Add(-24 * time.Hour), End: start.Add(-24*time.Hour + 125*time.Second)},
			{Number: 2, Start: start.Add(-23 * time.Hour), End: start.Add(-22*time.Hour + 5*time.Minute)},
		}},
		{Name: "watch_20261228_070000", Size: 400, Recording: true, Episodes: []recordings.Episode{
			{Number: 1, Start: start.Add(-48 * time.Hour)},
		}},
	}
	want := [][]string{
		{"pick_20261230_181508", "3", "2026-12-30 18:15", "29.3s", "21 MB"},
		{"patrol_20261229_090000", "2", "2026-12-29 18:15", "1h7m5s", "3.2 GB"},
		{"watch_20261228_070000", "1", "2026-12-28 18:15", "running", "400 B"},
	}
	if rows := runRows(runs); !reflect.DeepEqual(rows, want) {
		t.Errorf("rows = %q\nwant   %q", rows, want)
	}
}

func TestEpisodeRowsShowTheEpisodesOfARun(t *testing.T) {
	start := time.Date(2026, 12, 30, 18, 15, 11, 0, time.Local)
	run := &recordings.Run{Name: "pick_20261230_181508", Episodes: []recordings.Episode{
		{Number: 1, Task: "Pick up the cube and put it on the mark, then go back to the start", Start: start,
			End: start.Add(9300 * time.Millisecond), Status: "saved", Size: 20_900_000},
		{Number: 2, Reason: "Person seen", Start: start.Add(time.Minute), Status: "recording", Size: 400},
		{Number: 3, Action: "/move_to", Start: start.Add(2 * time.Minute),
			End: start.Add(2*time.Minute + 125*time.Second), Status: "cut_short", Size: 3_200_000_000},
	}}
	want := [][]string{
		{"1", "Pick up the cube and put it on the mark, then g…", "2026-12-30 18:15", "9.3s", "saved", "21 MB"},
		{"2", "Person seen", "2026-12-30 18:16", "running", "recording", "400 B"},
		{"3", "/move_to", "2026-12-30 18:17", "2m5s", "cut_short", "3.2 GB"},
	}
	if rows := episodeRows(run); !reflect.DeepEqual(rows, want) {
		t.Errorf("rows = %q\nwant   %q", rows, want)
	}
}

func TestTopicRowsShowWhatEachTopicHolds(t *testing.T) {
	start := time.Date(2026, 12, 30, 18, 15, 11, 0, time.Local)
	saved := &recordings.Episode{Number: 1, Start: start, End: start.Add(10 * time.Second)}
	topics := []recordings.Topic{
		{Name: "/joint_states", Type: "sensor_msgs/msg/JointState", Messages: 952, Rate: 100, Steady: 1001,
			LongestGap: 500 * time.Millisecond, First: start.Add(20 * time.Millisecond), Last: start.Add(9990 * time.Millisecond)},
		{Name: "/goal", Type: "geometry_msgs/msg/PoseStamped", Messages: 1, First: start.Add(2 * time.Second), Last: start.Add(2 * time.Second)},
		{Name: "/map", Type: "nav_msgs/msg/OccupancyGrid", SentOnce: true},
		{Name: "/scan", Type: "sensor_msgs/msg/LaserScan"},
		{Name: "/camera/image_raw"},
	}
	want := [][]string{
		{"/joint_states", "JointState", "952", "100.0/s", "1001", "500 ms", "+0.02 s", "-0.01 s"},
		{"/goal", "PoseStamped", "1", "", "", "", "+2.00 s", "-8.00 s"},
		{"/map", "OccupancyGrid", "sent once", "", "", "", "", ""},
		{"/scan", "LaserScan", "0", "", "", "", "", ""},
		{"/camera/image_raw", "", "0", "", "", "", "", ""},
	}
	if rows := topicRows(saved, topics); !reflect.DeepEqual(rows, want) {
		t.Errorf("rows = %q\nwant   %q", rows, want)
	}

	// An episode that is still recorded has no end to count back from.
	open := &recordings.Episode{Number: 2, Start: start}
	if row := topicRows(open, topics[:1])[0]; row[6] != "+0.02 s" || row[7] != "" {
		t.Errorf("row of an open episode = %q, want a first message and no last", row)
	}
}
