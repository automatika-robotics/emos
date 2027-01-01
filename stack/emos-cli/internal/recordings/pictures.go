package recordings

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/foxglove/mcap/go/mcap"
)

// The types of the messages that hold a picture.
const (
	compressedImage = "sensor_msgs/msg/CompressedImage"
	rawImage        = "sensor_msgs/msg/Image"
)

// layouts are the raw encodings a JPEG can be made of. The bytes a pixel takes,
// and for a pixel of three colours where its red and its blue are.
var layouts = map[string]struct{ size, red, blue int }{
	"rgb8":        {3, 0, 2},
	"bgr8":        {3, 2, 0},
	"rgba8":       {4, 0, 2},
	"bgra8":       {4, 2, 0},
	"mono8":       {1, 0, 0},
	"yuv422_yuy2": {2, 0, 0},
}

// ErrNoPicture is returned when there is no picture to show.
var ErrNoPicture = errors.New("no picture")

// errNoCamera is the ErrNoPicture of an episode whose files hold no camera
// topic at all.
var errNoCamera = fmt.Errorf("%w: no camera topic was recorded", ErrNoPicture)

// isPicture reports whether a message of that type holds a picture.
func isPicture(kind string) bool {
	return kind == compressedImage || kind == rawImage
}

// Picture is one picture of an episode.
type Picture struct {
	Topic string
	// File is the recording file the message is in, and Stamp when it arrived,
	// in nanoseconds.
	File  string
	Stamp uint64

	kind string
}

// Picture finds the picture that came on topic nearest the middle of the
// episode, or the newest one while the episode has no end. With no topic it is
// of the first camera topic by name.
func (e *Episode) Picture(topic string) (*Picture, error) {
	from, to := e.window()
	// Aim at the newest picture of an episode with no end
	aim := uint64(math.MaxUint64)
	if !e.End.IsZero() {
		aim = from + (to-from)/2
	}
	cameras := false
	nearest := map[string]*Picture{}
	for _, name := range e.Files {
		if slices.Contains(e.Missing, name) {
			continue
		}
		path := filepath.Join(e.dir, name)
		err := readIndex(path, func(camera, kind string, arrived []uint64) {
			if !isPicture(kind) {
				return
			}
			cameras = true
			if topic != "" && camera != topic {
				return
			}
			for _, stamp := range arrived {
				if stamp < from || stamp > to {
					continue
				}
				best := nearest[camera]
				if best == nil || max(stamp, aim)-min(stamp, aim) < max(best.Stamp, aim)-min(best.Stamp, aim) {
					nearest[camera] = &Picture{Topic: camera, File: path, Stamp: stamp, kind: kind}
				}
			}
		})
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	if !cameras {
		return nil, errNoCamera
	}
	if topic == "" && len(nearest) > 0 {
		topic = slices.Sorted(maps.Keys(nearest))[0]
	}
	picture := nearest[topic]
	if picture == nil {
		return nil, fmt.Errorf("%w came during this episode", ErrNoPicture)
	}
	return picture, nil
}

// Picture finds the picture of the first episode of the run that has one.
func (r *Run) Picture() (*Picture, error) {
	for i := range r.Episodes {
		picture, err := r.Episodes[i].Picture("")
		// An episode without a camera topic speaks for the whole run
		if errors.Is(err, errNoCamera) || !errors.Is(err, ErrNoPicture) {
			return picture, err
		}
	}
	return nil, fmt.Errorf("%w came during this run", ErrNoPicture)
}

// Image reads the picture and returns it as an image file. The one a camera
// driver made, or a JPEG made here of a raw picture.
func (p *Picture) Image() ([]byte, error) {
	file, err := os.Open(p.File)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	reader, err := mcap.NewReader(file)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	at, err := reader.Messages(mcap.WithTopics([]string{p.Topic}), mcap.StartingAtNanos(p.Stamp), mcap.EndingAtNanos(p.Stamp))
	if err != nil {
		return nil, err
	}
	_, _, found, err := at.NextInto(nil)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p.File, err)
	}

	if len(found.Data) < 4 || found.Data[1] != 1 {
		return nil, fmt.Errorf("the message on %s is not written as little endian CDR", p.Topic)
	}
	// Read past the four bytes that say how the message is written
	message := &cdr{data: found.Data, at: 4}
	// Read past the header: the time in two numbers and the frame
	message.u32()
	message.u32()
	message.text()
	if p.kind == rawImage {
		return rawJPEG(message)
	}
	format := message.text()
	picture := message.bytes()
	if message.short {
		return nil, fmt.Errorf("the message on %s ends before its picture does", p.Topic)
	}
	if !strings.HasPrefix(http.DetectContentType(picture), "image/") {
		return nil, fmt.Errorf("%w: the format %q cannot be shown", ErrNoPicture, format)
	}
	return picture, nil
}

// rawJPEG makes a JPEG of a sensor_msgs/Image, read from after its header.
func rawJPEG(message *cdr) ([]byte, error) {
	height := int(message.u32())
	width := int(message.u32())
	encoding := message.text()
	// Read past the flag that says whether the pixels are big endian
	message.take(1)
	step := int(message.u32())
	pixels := message.bytes()
	layout, known := layouts[encoding]
	if !known {
		return nil, fmt.Errorf("%w: the %s encoding cannot be shown", ErrNoPicture, encoding)
	}
	if message.short || width <= 0 || height <= 0 || step < width*layout.size || len(pixels) < step*height {
		return nil, errors.New("the picture's message does not hold the pixels it names")
	}

	var picture image.Image
	bounds := image.Rect(0, 0, width, height)
	switch encoding {
	case "mono8":
		gray := image.NewGray(bounds)
		for y := 0; y < height; y++ {
			copy(gray.Pix[y*gray.Stride:], pixels[y*step:y*step+width])
		}
		picture = gray
	case "yuv422_yuy2":
		// Two pixels share their colour: Y0 U Y1 V
		yuv := image.NewYCbCr(bounds, image.YCbCrSubsampleRatio422)
		for y := 0; y < height; y++ {
			row := pixels[y*step:]
			for x := 0; x < width; x++ {
				yuv.Y[y*yuv.YStride+x] = row[2*x]
			}
			for pair := 0; pair < width/2; pair++ {
				yuv.Cb[y*yuv.CStride+pair] = row[4*pair+1]
				yuv.Cr[y*yuv.CStride+pair] = row[4*pair+3]
			}
		}
		picture = yuv
	default:
		rgba := image.NewRGBA(bounds)
		for y := 0; y < height; y++ {
			row := pixels[y*step:]
			out := rgba.Pix[y*rgba.Stride:]
			for x := 0; x < width; x++ {
				out[4*x] = row[layout.size*x+layout.red]
				out[4*x+1] = row[layout.size*x+1]
				out[4*x+2] = row[layout.size*x+layout.blue]
				out[4*x+3] = 255
			}
		}
		picture = rgba
	}
	var file bytes.Buffer
	if err := jpeg.Encode(&file, picture, nil); err != nil {
		return nil, err
	}
	return file.Bytes(), nil
}

// cdr reads the fields of a ROS 2 message in their order.
type cdr struct {
	data []byte
	at   int
	// short is set when the message ended before a field that was read.
	short bool
}

// take reads the next n bytes.
func (c *cdr) take(n int) []byte {
	if c.short || n < 0 || n > len(c.data)-c.at {
		c.short = true
		return nil
	}
	c.at += n
	return c.data[c.at-n : c.at]
}

// u32 reads a number of four bytes, which starts at a multiple of four bytes
// from the end of the message's first four.
func (c *cdr) u32() uint32 {
	c.take((4 - c.at%4) % 4)
	field := c.take(4)
	if field == nil {
		return 0
	}
	return binary.LittleEndian.Uint32(field)
}

// bytes reads a list of bytes: its length, then the bytes.
func (c *cdr) bytes() []byte {
	return c.take(int(c.u32()))
}

// text reads a string. A list of bytes that ends with a zero.
func (c *cdr) text() string {
	return strings.TrimSuffix(string(c.bytes()), "\x00")
}
