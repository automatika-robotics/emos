package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"strconv"
	"syscall"
	"time"

	"github.com/automatika-robotics/emos-cli/internal/config"
	"github.com/automatika-robotics/emos-cli/internal/recordings"
	"github.com/automatika-robotics/emos-cli/internal/runner"
	"github.com/automatika-robotics/emos-cli/internal/ui"
	"github.com/charmbracelet/x/ansi"
	"github.com/dustin/go-humanize"
	"github.com/spf13/cobra"
)

// shownRuns is how many runs the list shows at a time.
const shownRuns = 20

var dataLsAll bool

var dataCmd = &cobra.Command{
	Use:   "data",
	Short: "See and manage what recipes recorded",
	Long: "See and manage what recipes recorded.\n\n" +
		"A recipe that records keeps its episodes in ~/emos/recordings, in one\n" +
		"folder for each run of the recipe.",
}

func init() {
	lsCmd := &cobra.Command{
		Use:   "ls [run]",
		Short: "List the recording runs, or the episodes of one",
		Args:  cobra.MaximumNArgs(1),
		RunE:  runDataLs,
	}
	lsCmd.Flags().BoolVar(&dataLsAll, "all", false,
		fmt.Sprintf("List every run, not only the newest %d", shownRuns))
	dataCmd.AddCommand(lsCmd)
	dataCmd.AddCommand(&cobra.Command{
		Use:   "show <run> <episode>",
		Short: "Show what an episode holds of each topic",
		Args:  cobra.ExactArgs(2),
		RunE:  runDataShow,
	})
	dataCmd.AddCommand(&cobra.Command{
		Use:   "rm <run> [episode]",
		Short: "Delete a recording run, or one of its episodes",
		Args:  cobra.RangeArgs(1, 2),
		RunE:  runDataRm,
	})
	dataCmd.AddCommand(&cobra.Command{
		Use:   "repair",
		Short: "Repair the recordings that killed recipes left unfinished",
		Args:  cobra.NoArgs,
		RunE:  runDataRepair,
	})
	rootCmd.AddCommand(dataCmd)
}

func runDataLs(cmd *cobra.Command, args []string) error {
	if len(args) == 1 {
		run, err := recordings.Find(config.RecordingsDir, args[0])
		if err != nil {
			return explainData(err)
		}
		ui.Header("EPISODES OF " + run.Name)
		ui.PrintTable([]string{"EPISODE", "WHAT", "START", "LENGTH", "STATUS", "SIZE"}, episodeRows(run))
		ui.Faint(fmt.Sprintf("%d episode(s), %s", len(run.Episodes), humanize.Bytes(uint64(run.Size))))
		ui.Faint(fmt.Sprintf("See what an episode holds with 'emos data show %s <episode>'.", run.Name))
		noteRunState(run)
		return nil
	}

	runs, err := recordings.List(config.RecordingsDir)
	if err != nil {
		return err
	}
	if len(runs) == 0 {
		ui.Info(fmt.Sprintf("No recordings yet in %s.", config.RecordingsDir))
		return nil
	}

	ui.Header("RECORDINGS")
	var (
		episodes int
		size     int64
	)
	for _, run := range runs {
		episodes += len(run.Episodes)
		size += run.Size
	}
	shown := runs
	if !dataLsAll && len(runs) > shownRuns {
		shown = runs[:shownRuns]
	}
	ui.PrintTable([]string{"RUN", "EPISODES", "START", "LENGTH", "SIZE"}, runRows(shown))
	summary := fmt.Sprintf("%d episode(s) in %d run(s), %s in %s", episodes, len(runs), humanize.Bytes(uint64(size)), config.RecordingsDir)
	var disk syscall.Statfs_t
	if syscall.Statfs(config.RecordingsDir, &disk) == nil {
		summary += fmt.Sprintf(", %s free", humanize.Bytes(disk.Bavail*uint64(disk.Bsize)))
	}
	ui.Faint(summary)
	if older := len(runs) - len(shown); older > 0 {
		ui.Faint(fmt.Sprintf("%d older run(s) are not shown. See them with 'emos data ls --all'.", older))
	}
	ui.Faint("See the episodes of a run with 'emos data ls <run>'.")
	for i := range runs {
		noteRunState(&runs[i])
	}
	return nil
}

func runDataShow(cmd *cobra.Command, args []string) error {
	run, err := recordings.Find(config.RecordingsDir, args[0])
	if err != nil {
		return explainData(err)
	}
	episode, err := episodeOf(run, args[1])
	if err != nil {
		return explainData(err)
	}
	topics, err := episode.Topics()
	if err != nil {
		return err
	}

	ui.Header(fmt.Sprintf("EPISODE %d OF %s", episode.Number, run.Name))
	if what := episode.What(); what != "" {
		ui.Info(what)
	}
	if len(episode.Goal) > 0 {
		var goal bytes.Buffer
		if err := json.Compact(&goal, episode.Goal); err != nil {
			return err
		}
		ui.Info("Goal: " + ansi.Truncate(goal.String(), 200, "…"))
	}
	if episode.Result != "" {
		ui.Info("Result: " + episode.Result)
	}
	ui.Info(fmt.Sprintf("%s, started %s, %s", episode.Status,
		episode.Start.Local().Format("2006-01-02 15:04:05"), episodeLength(episode)))
	ui.Info(fmt.Sprintf("%s in %d file(s)", humanize.Bytes(uint64(episode.Size)), len(episode.Files)))
	if len(topics) == 0 {
		ui.Info("No data of this episode is on disk.")
	} else {
		fmt.Println()
		ui.PrintTable([]string{"TOPIC", "TYPE", "MESSAGES", "RATE", "IF STEADY", "LONGEST GAP", "FIRST", "LAST"}, topicRows(episode, topics))
		ui.Faint("IF STEADY: how many messages a steady stream at that rate gives between the first and the last.")
		ui.Faint("FIRST and LAST: when they arrived, after the start and before the end of the episode.")
	}
	for _, topic := range topics {
		if topic.Messages == 0 && !topic.SentOnce {
			ui.Warn("No message on " + topic.Name)
		}
	}
	for _, name := range episode.Missing {
		ui.Warn("Missing file: " + name)
	}
	for _, name := range episode.Lost {
		ui.Warn("Lost while recording: " + name)
	}
	return nil
}

func runDataRm(cmd *cobra.Command, args []string) error {
	run, err := recordings.Find(config.RecordingsDir, args[0])
	if err != nil {
		return explainData(err)
	}
	what := fmt.Sprintf("run %s (%s)", run.Name, humanize.Bytes(uint64(run.Size)))
	if len(args) == 2 {
		episode, err := episodeOf(run, args[1])
		if err != nil {
			return explainData(err)
		}
		what = fmt.Sprintf("episode %d of run %s", episode.Number, run.Name)
	}
	if run.Recording {
		ui.Error("A recipe is recording an episode of this run. Stop the recipe first.")
		return fmt.Errorf("run %s is being recorded", run.Name)
	}

	if !ui.Confirm(fmt.Sprintf("Delete %s? This cannot be undone", what)) {
		ui.Info("Left alone.")
		return nil
	}
	if err := runner.RunRecordings(config.LoadConfig(), os.Stdout, append([]string{"rm"}, args...)...); err != nil {
		return err
	}
	ui.Success(fmt.Sprintf("Deleted %s.", what))
	return nil
}

func runDataRepair(cmd *cobra.Command, args []string) error {
	return runner.RunRecordings(config.LoadConfig(), os.Stdout, "repair")
}

// noteRunState says that a run is being recorded, or was left unfinished.
func noteRunState(run *recordings.Run) {
	switch {
	case run.Recording:
		ui.Info(run.Name + ": a recipe is recording an episode.")
	case run.Unfinished:
		ui.Warn(run.Name + ": a killed recipe left it unfinished. Repair it with 'emos data repair'.")
	}
}

// runRows are the rows of the list of runs.
func runRows(runs []recordings.Run) [][]string {
	rows := make([][]string, len(runs))
	for i, run := range runs {
		var (
			length time.Duration
			start  string
		)
		for _, episode := range run.Episodes {
			if !episode.End.IsZero() {
				length += episode.End.Sub(episode.Start)
			}
		}
		if len(run.Episodes) > 0 {
			start = run.Episodes[0].Start.Local().Format("2006-01-02 15:04")
		}
		recorded := length.Round(100 * time.Millisecond).String()
		if length == 0 && run.Recording {
			recorded = "running"
		}
		rows[i] = []string{run.Name, strconv.Itoa(len(run.Episodes)), start, recorded, humanize.Bytes(uint64(run.Size))}
	}
	return rows
}

// episodeRows are the per episode rows of the list of a run.
func episodeRows(run *recordings.Run) [][]string {
	rows := make([][]string, len(run.Episodes))
	for i, episode := range run.Episodes {
		rows[i] = []string{
			strconv.Itoa(episode.Number),
			ansi.Truncate(episode.What(), 48, "…"),
			episode.Start.Local().Format("2006-01-02 15:04"),
			episodeLength(&episode),
			episode.Status,
			humanize.Bytes(uint64(episode.Size)),
		}
	}
	return rows
}

// topicRows are the per topic rows of what an episode holds.
func topicRows(episode *recordings.Episode, topics []recordings.Topic) [][]string {
	rows := make([][]string, len(topics))
	for i, topic := range topics {
		// Name the type without its package, to keep the table narrow.
		row := []string{topic.Name, path.Base(topic.Type), strconv.Itoa(topic.Messages), "", "", "", "", ""}
		if topic.Messages == 0 && topic.SentOnce {
			row[2] = "sent once"
		}
		if topic.Rate > 0 {
			row[3] = fmt.Sprintf("%.1f/s", topic.Rate)
			row[4] = strconv.Itoa(topic.Steady)
			row[5] = fmt.Sprintf("%.0f ms", float64(topic.LongestGap)/float64(time.Millisecond))
		}
		if topic.Messages > 0 {
			row[6] = fmt.Sprintf("+%.2f s", topic.First.Sub(episode.Start).Seconds())
			if !episode.End.IsZero() {
				row[7] = fmt.Sprintf("-%.2f s", episode.End.Sub(topic.Last).Seconds())
			}
		}
		rows[i] = row
	}
	return rows
}

// episodeOf resolves the episode number a command was given.
func episodeOf(run *recordings.Run, number string) (*recordings.Episode, error) {
	n, err := strconv.Atoi(number)
	if err != nil {
		return nil, fmt.Errorf("%q is not the number of an episode", number)
	}
	return run.Episode(n)
}

// explainData says what to do about a run or an episode that is not there.
func explainData(err error) error {
	var (
		noRun     *recordings.ErrNoSuchRun
		noEpisode *recordings.ErrNoSuchEpisode
	)
	switch {
	case errors.As(err, &noRun):
		ui.Error(fmt.Sprintf("No run '%s' in %s.", noRun.Name, noRun.Dir))
		ui.Faint("List them with 'emos data ls'.")
	case errors.As(err, &noEpisode):
		ui.Error(fmt.Sprintf("Run '%s' has no episode %d.", noEpisode.Run, noEpisode.Number))
		ui.Faint(fmt.Sprintf("List them with 'emos data ls %s'.", noEpisode.Run))
	}
	return err
}

// episodeLength is how long an episode lasted, for a table.
func episodeLength(episode *recordings.Episode) string {
	if episode.End.IsZero() {
		return "running"
	}
	return episode.End.Sub(episode.Start).Round(100 * time.Millisecond).String()
}
