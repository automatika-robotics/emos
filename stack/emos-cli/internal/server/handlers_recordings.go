package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/automatika-robotics/emos-cli/internal/config"
	"github.com/automatika-robotics/emos-cli/internal/recordings"
	"github.com/automatika-robotics/emos-cli/internal/runner"
)

// RecordingsView is the wire shape for /recordings with the runs that recorded
type RecordingsView struct {
	// Path is the folder the recordings are in.
	Path string `json:"path"`
	// Bytes is what the recordings take on disk, and FreeBytes what is left on
	// it.
	Bytes     int64  `json:"bytes"`
	FreeBytes uint64 `json:"free_bytes"`
	// Unfinished says a killed recipe left a run that a repair closes.
	Unfinished bool              `json:"unfinished"`
	Runs       []RecordedRunView `json:"runs"`
}

// RecordedRunView is one run in /recordings.
type RecordedRunView struct {
	Name         string    `json:"name"`
	EpisodeCount int       `json:"episode_count"`
	Start        time.Time `json:"start"`
	// LengthS is how long its finished episodes are together, in seconds.
	LengthS float64 `json:"length_s"`
	Bytes   int64   `json:"bytes"`
	// Recording is set while a recipe records an episode of the run.
	Recording bool `json:"recording"`
	// Unfinished is set when a killed recipe left an episode of the run open.
	Unfinished bool `json:"unfinished"`
}

// RecordedRunDetail is the wire shape for /recordings/{run}.
type RecordedRunDetail struct {
	RecordedRunView
	Path     string        `json:"path"`
	Episodes []EpisodeView `json:"episodes"`
}

// EpisodeView is one episode in /recordings/{run}.
type EpisodeView struct {
	Number int `json:"number"`
	// One of the three says what the episode is of. The task the recipe
	// named, the reason an event kept it, or the action server whose goal it
	// is of.
	Task   string    `json:"task,omitempty"`
	Reason string    `json:"reason,omitempty"`
	Action string    `json:"action,omitempty"`
	Start  time.Time `json:"start"`
	// End is left out while the episode is being recorded.
	End    *time.Time `json:"end,omitempty"`
	Status string     `json:"status"`
	// Result is how the goal of an action ended.
	Result string `json:"result,omitempty"`
	// Bytes is what its files take. Episodes of a run can share files.
	Bytes int64 `json:"bytes"`
}

// EpisodeDetail is the wire shape for /recordings/{run}/episodes/{number}.
type EpisodeDetail struct {
	EpisodeView
	Run string `json:"run"`
	// Goal is the goal of an action, as the episode's file has it.
	Goal     json.RawMessage `json:"goal,omitempty"`
	Files    []string        `json:"files"`
	SentOnce string          `json:"sent_once,omitempty"`
	// Missing are the files of the episode that are not on disk, and Lost the
	// ones the recorder could not keep.
	Missing []string    `json:"missing,omitempty"`
	Lost    []string    `json:"lost,omitempty"`
	Topics  []TopicView `json:"topics"`
}

// TopicView is what an episode holds of one topic.
type TopicView struct {
	Name string `json:"name"`
	Type string `json:"type"`
	// Camera is set for a topic whose messages are pictures.
	Camera bool `json:"camera,omitempty"`
	// Messages is how many arrived during the episode.
	Messages int `json:"messages"`
	// SentOnce is set when the last message from before the episode is kept
	// with it, as for a map.
	SentOnce bool `json:"sent_once,omitempty"`
	// Rate is its usual number of messages a second, and Steady how many a
	// stream at that rate gives between the first and the last. Left out when
	// too few came to tell.
	Rate        float64 `json:"rate,omitempty"`
	Steady      int     `json:"steady,omitempty"`
	LongestGapS float64 `json:"longest_gap_s,omitempty"`
	// First and Last are when its first and its last message arrived.
	First *time.Time `json:"first,omitempty"`
	Last  *time.Time `json:"last,omitempty"`
}

func recordedRunView(run *recordings.Run) RecordedRunView {
	return RecordedRunView{
		Name:         run.Name,
		EpisodeCount: len(run.Episodes),
		Start:        run.Episodes[0].Start,
		LengthS:      run.Length().Seconds(),
		Bytes:        run.Size,
		Recording:    run.Recording,
		Unfinished:   run.Unfinished,
	}
}

func episodeView(episode *recordings.Episode) EpisodeView {
	view := EpisodeView{
		Number: episode.Number,
		Task:   episode.Task,
		Reason: episode.Reason,
		Action: episode.Action,
		Start:  episode.Start,
		Status: episode.Status,
		Result: episode.Result,
		Bytes:  episode.Size,
	}
	if !episode.End.IsZero() {
		view.End = &episode.End
	}
	return view
}

func (s *Server) handleRecordingsList(w http.ResponseWriter, r *http.Request) {
	runs, err := recordings.List(config.RecordingsDir)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, codeInternal, err.Error())
		return
	}
	view := RecordingsView{Path: config.RecordingsDir, Runs: make([]RecordedRunView, len(runs))}
	for i := range runs {
		view.Runs[i] = recordedRunView(&runs[i])
		view.Bytes += runs[i].Size
		view.Unfinished = view.Unfinished || runs[i].Unfinished
	}
	var disk syscall.Statfs_t
	if syscall.Statfs(config.RecordingsDir, &disk) == nil {
		view.FreeBytes = disk.Bavail * uint64(disk.Bsize)
	}
	writeJSON(w, http.StatusOK, view)
}

// findRecording resolves the run a request names, and the episode when it
// names one, answering the request itself when it cannot.
func (s *Server) findRecording(w http.ResponseWriter, r *http.Request) (*recordings.Run, *recordings.Episode, bool) {
	run, err := recordings.Find(config.RecordingsDir, chi.URLParam(r, "run"))
	var missing *recordings.ErrNoSuchRun
	switch {
	case errors.As(err, &missing):
		writeErr(w, http.StatusNotFound, codeNotFound, "no run named "+missing.Name)
		return nil, nil, false
	case err != nil:
		writeErr(w, http.StatusInternalServerError, codeInternal, err.Error())
		return nil, nil, false
	}
	named := chi.URLParam(r, "number")
	if named == "" {
		return run, nil, true
	}
	// A name that is not a number is not the number of any episode
	number, _ := strconv.Atoi(named)
	episode, err := run.Episode(number)
	if err != nil {
		writeErr(w, http.StatusNotFound, codeNotFound, fmt.Sprintf("run %s has no episode %s", run.Name, named))
		return nil, nil, false
	}
	return run, episode, true
}

func (s *Server) handleRecordedRunGet(w http.ResponseWriter, r *http.Request) {
	run, _, ok := s.findRecording(w, r)
	if !ok {
		return
	}
	detail := RecordedRunDetail{
		RecordedRunView: recordedRunView(run),
		Path:            run.Path,
		Episodes:        make([]EpisodeView, len(run.Episodes)),
	}
	for i := range run.Episodes {
		detail.Episodes[i] = episodeView(&run.Episodes[i])
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) handleEpisodeGet(w http.ResponseWriter, r *http.Request) {
	run, episode, ok := s.findRecording(w, r)
	if !ok {
		return
	}
	topics, err := episode.Topics()
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, codeBadRequest, "the episode's files cannot be read: "+err.Error())
		return
	}
	detail := EpisodeDetail{
		EpisodeView: episodeView(episode),
		Run:         run.Name,
		Goal:        episode.Goal,
		Files:       episode.Files,
		SentOnce:    episode.SentOnce,
		Missing:     episode.Missing,
		Lost:        episode.Lost,
		Topics:      make([]TopicView, len(topics)),
	}
	for i, topic := range topics {
		view := TopicView{
			Name:        topic.Name,
			Type:        topic.Type,
			Camera:      topic.Camera,
			Messages:    topic.Messages,
			SentOnce:    topic.SentOnce,
			Rate:        topic.Rate,
			Steady:      topic.Steady,
			LongestGapS: topic.LongestGap.Seconds(),
		}
		if topic.Messages > 0 {
			view.First, view.Last = &topic.First, &topic.Last
		}
		detail.Topics[i] = view
	}
	writeJSON(w, http.StatusOK, detail)
}

// handleRecordingPicture serves the picture of an episode, or of a run.
// A recording without a picture is answered with no content and not as an error.
func (s *Server) handleRecordingPicture(w http.ResponseWriter, r *http.Request) {
	run, episode, ok := s.findRecording(w, r)
	if !ok {
		return
	}
	var (
		picture *recordings.Picture
		file    []byte
		err     error
	)
	if episode == nil {
		picture, err = run.Picture()
	} else {
		picture, err = episode.Picture(r.URL.Query().Get("topic"))
	}
	if err == nil {
		file, err = picture.Image()
	}
	switch {
	case errors.Is(err, recordings.ErrNoPicture):
		w.WriteHeader(http.StatusNoContent)
		return
	case err != nil:
		writeErr(w, http.StatusUnprocessableEntity, codeBadRequest, "the picture cannot be read: "+err.Error())
		return
	}
	// Revalidated on every use
	w.Header().Set("Cache-Control", "private, no-cache")
	http.ServeContent(w, r, "", time.Unix(0, int64(picture.Stamp)), bytes.NewReader(file))
}

// handleRecordingArchive sends a run, or one of its episodes, as a zip. A
// failure after the first byte can only cut the download short.
func (s *Server) handleRecordingArchive(w http.ResponseWriter, r *http.Request) {
	run, episode, ok := s.findRecording(w, r)
	if !ok {
		return
	}
	name, open := run.Name, run.Recording || run.Unfinished
	if episode != nil {
		name, open = fmt.Sprintf("%s_episode_%d", run.Name, episode.Number), episode.End.IsZero()
	}
	switch {
	case open && run.Recording:
		writeErr(w, http.StatusConflict, codeConflict,
			"A recipe is still recording this. It can be downloaded once the episode is saved.")
		return
	case open:
		writeErr(w, http.StatusConflict, codeConflict,
			"A killed recipe left this unfinished. Repair the recordings first.")
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition",
		mime.FormatMediaType("attachment", map[string]string{"filename": name + ".zip"}))
	if err := run.WriteArchive(w, episode); err != nil {
		s.log.Error("recording download cut short", "recording", name, "error", err)
	}
}

// handleRecordingDelete removes a run, or one of its episodes with the files
// no other episode needs, through Sugarcoat's own tool.
func (s *Server) handleRecordingDelete(w http.ResponseWriter, r *http.Request) {
	run, episode, ok := s.findRecording(w, r)
	if !ok {
		return
	}
	if run.Recording {
		writeErr(w, http.StatusConflict, codeConflict,
			"A recipe is recording an episode of this run. Stop the recipe first.")
		return
	}
	args := []string{"rm", run.Name}
	if episode != nil {
		args = append(args, strconv.Itoa(episode.Number))
	}
	var said bytes.Buffer
	if err := runner.RunRecordings(s.cfg, &said, &said, args...); err != nil {
		s.log.Error("removing a recording failed", "error", err, "output", strings.TrimSpace(said.String()))
		writeErr(w, http.StatusInternalServerError, codeInternal, withLastLine(err, &said).Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleRecordingsRepair closes the episodes killed recipes left open, through
// Sugarcoat's own tool, and answers with what the tool closed.
func (s *Server) handleRecordingsRepair(w http.ResponseWriter, r *http.Request) {
	var said, failed bytes.Buffer
	if err := runner.RunRecordings(s.cfg, &said, &failed, "repair"); err != nil {
		s.log.Error("repairing the recordings failed", "error", err, "output", strings.TrimSpace(failed.String()))
		writeErr(w, http.StatusInternalServerError, codeInternal, withLastLine(err, &failed).Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"output": strings.TrimSpace(said.String())})
}
