package recordings

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// rosMessage writes a ROS 2 message of those fields as a recorder stores it,
// after the header every picture message starts with.
func rosMessage(fields ...any) []byte {
	message := []byte{0, 1, 0, 0}
	number := func(value uint32) {
		for len(message)%4 != 0 {
			message = append(message, 0)
		}
		message = binary.LittleEndian.AppendUint32(message, value)
	}
	for _, field := range append([]any{uint32(1798654500), uint32(250), "camera_link"}, fields...) {
		switch value := field.(type) {
		case uint8:
			message = append(message, value)
		case uint32:
			number(value)
		case string:
			number(uint32(len(value) + 1))
			message = append(append(message, value...), 0)
		case []byte:
			number(uint32(len(value)))
			message = append(message, value...)
		}
	}
	return message
}

// rawMessage is a sensor_msgs/Image of 16 by 8 pixels of one colour, with rows
// that are longer than their pixels. group is the bytes of one pixel, or of
// two for an encoding in which two pixels share their colour.
func rawMessage(encoding string, group []byte, shared bool) []byte {
	const width, height = 16, 8
	groups := width
	if shared {
		groups = width / 2
	}
	step := groups*len(group) + 3
	pixels := make([]byte, step*height)
	for y := 0; y < height; y++ {
		for x := 0; x < groups; x++ {
			copy(pixels[y*step+x*len(group):], group)
		}
	}
	return rosMessage(uint32(height), uint32(width), encoding, uint8(0), uint32(step), pixels)
}

// grayJPEG is a JPEG file of one level of gray.
func grayJPEG(t *testing.T, level uint8) []byte {
	t.Helper()
	picture := image.NewGray(image.Rect(0, 0, 16, 8))
	for i := range picture.Pix {
		picture.Pix[i] = level
	}
	var file bytes.Buffer
	if err := jpeg.Encode(&file, picture, nil); err != nil {
		t.Fatal(err)
	}
	return file.Bytes()
}

// episodeOf finds an episode of the run in dir.
func episodeOf(t *testing.T, dir, run string, number int) *Episode {
	t.Helper()
	found, err := Find(dir, run)
	if err != nil {
		t.Fatal(err)
	}
	episode, err := found.Episode(number)
	if err != nil {
		t.Fatal(err)
	}
	return episode
}

func TestPictureIsTheOneNearestTheMiddleOfTheEpisode(t *testing.T) {
	dir := t.TempDir()
	run := filepath.Join(dir, "pick_20261230_181500")
	// A picture a second, each of the gray of its second, in two files.
	byTheSecond := func(s stream, n int) []byte {
		return rosMessage("bgr8; jpeg compressed bgr8", grayJPEG(t, uint8(20*s.arrived[n])))
	}
	writeMessages(t, run, "sensors_0.mcap", byTheSecond,
		stream{"/wrist/compressed", compressedImage, every(1, 1, 4)},
		stream{"/overhead/compressed", compressedImage, every(1, 1, 4)},
		stream{"/joint_states", "sensor_msgs/msg/JointState", every(0.1, 0, 4.9)})
	writeMessages(t, run, "sensors_1.mcap", byTheSecond,
		stream{"/wrist/compressed", compressedImage, every(1, 5, 12)},
		stream{"/overhead/compressed", compressedImage, every(1, 5, 12)})
	files := map[string]any{"files": []string{"sensors_0.mcap", "sensors_1.mcap"}}
	writeEpisode(t, run, 1, 10.4, files)
	writeEpisode(t, run, 2, 0, files)

	cases := []struct {
		episode int
		topic   string
		want    string
		second  float64
	}{
		{1, "/wrist/compressed", "/wrist/compressed", 5},
		// With no topic named, the first camera by name.
		{1, "", "/overhead/compressed", 5},
		// An episode with no end shows its newest picture.
		{2, "/wrist/compressed", "/wrist/compressed", 12},
	}
	for _, c := range cases {
		picture, err := episodeOf(t, dir, "pick_20261230_181500", c.episode).Picture(c.topic)
		if err != nil {
			t.Fatalf("episode %d, topic %q: %v", c.episode, c.topic, err)
		}
		arrived := time.Unix(0, int64(picture.Stamp)).Sub(began).Seconds()
		if picture.Topic != c.want || arrived != c.second {
			t.Errorf("episode %d, topic %q: picture of %s at %v s, want %s at %v s", c.episode, c.topic, picture.Topic, arrived, c.want, c.second)
		}
		file, err := picture.Image()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(file, grayJPEG(t, uint8(20*c.second))) {
			t.Errorf("episode %d, topic %q: the file is not the camera's own JPEG of that second", c.episode, c.topic)
		}
	}
}

func TestPictureOfARawCameraIsMadeAJPEG(t *testing.T) {
	// The same colour written in each encoding.
	const red, green, blue = 200, 60, 30
	luma, cb, cr := color.RGBToYCbCr(red, green, blue)
	encodings := map[string][]byte{
		"rgb8":        {red, green, blue},
		"bgr8":        {blue, green, red},
		"rgba8":       {red, green, blue, 255},
		"bgra8":       {blue, green, red, 255},
		"yuv422_yuy2": {luma, cb, luma, cr},
		"mono8":       {luma},
	}
	for encoding, pixel := range encodings {
		dir := t.TempDir()
		run := filepath.Join(dir, "pick_20261230_181500")
		writeMessages(t, run, "sensors_0.mcap",
			func(stream, int) []byte { return rawMessage(encoding, pixel, encoding == "yuv422_yuy2") },
			stream{"/camera/image_raw", rawImage, every(1, 1, 3)})
		writeEpisode(t, run, 1, 4, map[string]any{"files": []string{"sensors_0.mcap"}})

		picture, err := episodeOf(t, dir, "pick_20261230_181500", 1).Picture("")
		if err != nil {
			t.Fatalf("%s: %v", encoding, err)
		}
		file, err := picture.Image()
		if err != nil {
			t.Fatalf("%s: %v", encoding, err)
		}
		shown, err := jpeg.Decode(bytes.NewReader(file))
		if err != nil {
			t.Fatalf("%s: the file is no JPEG: %v", encoding, err)
		}
		if size := shown.Bounds().Size(); size != image.Pt(16, 8) {
			t.Errorf("%s: picture of %v, want 16 by 8", encoding, size)
		}
		want := color.RGBA{red, green, blue, 255}
		if encoding == "mono8" {
			want = color.RGBA{luma, luma, luma, 255}
		}
		got := color.RGBAModel.Convert(shown.At(8, 4)).(color.RGBA)
		for i, channel := range [][2]uint8{{got.R, want.R}, {got.G, want.G}, {got.B, want.B}} {
			if diff := int(channel[0]) - int(channel[1]); diff < -6 || diff > 6 {
				t.Errorf("%s: colour %v, want about %v (channel %d)", encoding, got, want, i)
			}
		}
	}
}

func TestPictureOfARunIsOfItsFirstEpisodeThatHasOne(t *testing.T) {
	dir := t.TempDir()
	run := filepath.Join(dir, "pick_20261230_181500")
	writeMessages(t, run, "sensors_0.mcap",
		func(stream, int) []byte { return rosMessage("jpeg", grayJPEG(t, 100)) },
		stream{"/wrist/compressed", compressedImage, every(1, 6, 9)})
	files := map[string]any{"files": []string{"sensors_0.mcap"}}
	// The first episode was cut short before a picture came.
	writeEpisode(t, run, 1, 0.5, files)
	writeEpisode(t, run, 2, 0, map[string]any{
		"start": began.Add(5 * time.Second).Format(time.RFC3339Nano),
		"end":   began.Add(10 * time.Second).Format(time.RFC3339Nano),
		"files": []string{"sensors_0.mcap"},
	})
	found, err := Find(dir, "pick_20261230_181500")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := found.Episodes[0].Picture(""); !errors.Is(err, ErrNoPicture) {
		t.Errorf("first episode: err = %v, want no picture", err)
	}
	picture, err := found.Picture()
	if err != nil {
		t.Fatal(err)
	}
	if arrived := time.Unix(0, int64(picture.Stamp)).Sub(began).Seconds(); arrived != 7 && arrived != 8 {
		t.Errorf("picture of the run arrived at %v s, want the middle of its second episode", arrived)
	}

	// A run without a camera is known from its first episode: the second one's
	// file cannot be read, and is not.
	bare := filepath.Join(dir, "patrol_20261230_181500")
	writeMCAP(t, bare, "state_0.mcap", stream{"/odom", "nav_msgs/msg/Odometry", every(0.1, 0, 5)})
	writeEpisode(t, bare, 1, 5, map[string]any{"files": []string{"state_0.mcap"}})
	writeFile(t, bare, "state_1.mcap", 100)
	writeEpisode(t, bare, 2, 5, map[string]any{"files": []string{"state_1.mcap"}})
	found, err = Find(dir, "patrol_20261230_181500")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := found.Picture(); !errors.Is(err, ErrNoPicture) {
		t.Errorf("run without a camera: err = %v, want no picture", err)
	}
}

func TestPictureThatCannotBeShownSaysWhy(t *testing.T) {
	cases := []struct {
		kind    string
		message []byte
		want    string
		none    bool
	}{
		{rawImage, rawMessage("16UC1", []byte{10, 20}, false), "16UC1", true},
		{compressedImage, rosMessage("16UC1; compressedDepth", make([]byte, 40)), "compressedDepth", true},
		// A message that ends before its pixels is an error, not a missing picture.
		{rawImage, rawMessage("rgb8", []byte{1, 2, 3}, false)[:120], "does not hold the pixels", false},
		{compressedImage, rosMessage("jpeg", grayJPEG(t, 100))[:60], "ends before its picture", false},
	}
	for _, c := range cases {
		dir := t.TempDir()
		run := filepath.Join(dir, "pick_20261230_181500")
		writeMessages(t, run, "sensors_0.mcap",
			func(stream, int) []byte { return c.message },
			stream{"/camera", c.kind, every(1, 1, 3)})
		writeEpisode(t, run, 1, 4, map[string]any{"files": []string{"sensors_0.mcap"}})
		picture, err := episodeOf(t, dir, "pick_20261230_181500", 1).Picture("")
		if err != nil {
			t.Fatal(err)
		}
		_, err = picture.Image()
		if err == nil || !strings.Contains(err.Error(), c.want) || errors.Is(err, ErrNoPicture) != c.none {
			t.Errorf("%s: err = %v, want one that names %q (no picture: %v)", c.kind, err, c.want, c.none)
		}
	}
}
