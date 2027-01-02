package recordings

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/foxglove/mcap/go/mcap"
)

// tickTopic is a topic Sugarcoat's recorders write every second to mark time.
const tickTopic = "/recording_tick"

// Topic is what an episode holds of one topic.
type Topic struct {
	Name string
	Type string
	// Camera is set for a topic whose messages are pictures.
	Camera bool
	// Messages is how many messages arrived during the episode.
	Messages int
	// SentOnce is set when the last message from before the episode is kept
	// with it, as for a map.
	SentOnce bool
	// Rate is the usual number of messages a second, 0 when too few came to
	// tell.
	Rate float64
	// Steady is how many messages a stream at that rate gives between the
	// first message and the last.
	Steady int
	// LongestGap is the longest time between two messages.
	LongestGap time.Duration
	// First and Last are WHEN the first and the last message arrived.
	First time.Time
	Last  time.Time
}

// Topics counts the messages of each topic that arrived during the episode,
// by name. It reads the index at the end of each file and no message. A topic
// the recipe records that no file holds is there without a message.
func (e *Episode) Topics() ([]Topic, error) {
	from, to := e.window()
	topics := map[string]*Topic{}
	stamps := map[string][]uint64{}
	for _, name := range e.files() {
		if slices.Contains(e.Missing, name) {
			continue
		}
		path := filepath.Join(e.dir, name)
		err := readIndex(path, func(topic, kind string, arrived []uint64) {
			if topic == tickTopic {
				return
			}
			if topics[topic] == nil {
				topics[topic] = &Topic{Name: topic, Type: kind, Camera: isPicture(kind)}
			}
			if name == e.SentOnce {
				topics[topic].SentOnce = true
				return
			}
			for _, stamp := range arrived {
				if stamp >= from && stamp <= to {
					stamps[topic] = append(stamps[topic], stamp)
				}
			}
		})
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}

	// Add the topics of the recipe that no file holds, once a data file is there.
	onDisk := func(name string) bool { return !slices.Contains(e.Missing, name) }
	if slices.ContainsFunc(e.Files, onDisk) {
		for _, name := range e.Asked {
			if topics[name] == nil {
				topics[name] = &Topic{Name: name}
			}
		}
	}

	found := make([]Topic, 0, len(topics))
	for name, topic := range topics {
		topic.measure(stamps[name])
		found = append(found, *topic)
	}
	sort.Slice(found, func(i, j int) bool { return found[i].Name < found[j].Name })
	return found, nil
}

// window is the time of the episode in nanoseconds, open at its end while the
// episode has none.
func (e *Episode) window() (from, to uint64) {
	from, to = uint64(e.Start.UnixNano()), uint64(math.MaxUint64)
	if !e.End.IsZero() {
		to = uint64(e.End.UnixNano())
	}
	return from, to
}

// measure fills in what the arrival times of a topic's messages say, in
// nanoseconds.
func (t *Topic) measure(arrived []uint64) {
	t.Messages = len(arrived)
	if len(arrived) == 0 {
		return
	}
	slices.Sort(arrived)
	first, last := arrived[0], arrived[len(arrived)-1]
	t.First, t.Last = time.Unix(0, int64(first)), time.Unix(0, int64(last))
	// A rate needs more than one gap to take the usual one from.
	if len(arrived) < 3 {
		return
	}
	gaps := make([]uint64, len(arrived)-1)
	for i := range gaps {
		gaps[i] = arrived[i+1] - arrived[i]
	}
	slices.Sort(gaps)
	t.LongestGap = time.Duration(gaps[len(gaps)-1])
	usual := gaps[len(gaps)/2]
	if usual == 0 {
		return
	}
	t.Rate = 1e9 / float64(usual)
	t.Steady = int(math.Round(float64(last-first)/float64(usual))) + 1
}

// readIndex calls topic for each topic of the MCAP file at path, in each chunk
// of the file, with its type and the times its messages there arrived.
func readIndex(path string, topic func(name, kind string, arrived []uint64)) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	reader, err := mcap.NewReader(file)
	if err != nil {
		return err
	}
	defer reader.Close()
	info, err := reader.Info()
	if err != nil {
		return err
	}
	stat, err := file.Stat()
	if err != nil {
		return err
	}
	kind := func(channel *mcap.Channel) string {
		if schema := info.Schemas[channel.SchemaID]; schema != nil {
			return schema.Name
		}
		return ""
	}
	// A topic that got no message is in no chunk.
	for _, channel := range info.Channels {
		topic(channel.Topic, kind(channel), nil)
	}
	for _, chunk := range info.ChunkIndexes {
		for id, offset := range chunk.MessageIndexOffsets {
			channel := info.Channels[id]
			if channel == nil {
				continue
			}
			index, err := readMessageIndex(file, offset, stat.Size())
			if err != nil {
				return err
			}
			arrived := make([]uint64, len(index.Records))
			for i, record := range index.Records {
				arrived[i] = record.Timestamp
			}
			topic(channel.Topic, kind(channel), arrived)
		}
	}
	return nil
}

// readMessageIndex reads the message index record at offset of a file of that
// size. One byte for the kind of record, eight for its length, then the record.
func readMessageIndex(file *os.File, offset uint64, size int64) (*mcap.MessageIndex, error) {
	head := make([]byte, 9)
	if _, err := file.ReadAt(head, int64(offset)); err != nil {
		return nil, err
	}
	if head[0] != byte(mcap.OpMessageIndex) {
		return nil, fmt.Errorf("no message index at offset %d", offset)
	}
	length := binary.LittleEndian.Uint64(head[1:])
	if length > uint64(size) {
		return nil, fmt.Errorf("message index at offset %d is longer than the file", offset)
	}
	record := make([]byte, length)
	if _, err := file.ReadAt(record, int64(offset)+9); err != nil {
		return nil, err
	}
	return mcap.ParseMessageIndex(record)
}
