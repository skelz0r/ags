package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/skelz0r/ags/internal/config"
)

const SnoozedFileName = "ags-snoozed.json"

const reasonLimit = 500

const snoozeMax = 90 * 24 * time.Hour

type snoozedFile struct {
	Keys map[string]Snooze `json:"keys"`
}

type Snooze struct {
	Key    string    `json:"key,omitempty"`
	At     time.Time `json:"at"`
	Until  time.Time `json:"until"`
	Above  *int64    `json:"above,omitempty"`
	Run    string    `json:"run"`
	Reason string    `json:"reason,omitempty"`
}

func (s Snooze) ActiveAt(now time.Time) bool {
	return now.Before(s.Until)
}

func (s Snooze) HoldsAt(now time.Time, count *int64) bool {
	if s.Above != nil && count != nil && *count >= *s.Above {
		return false
	}
	return s.ActiveAt(now)
}

func (s Snooze) Covers(entry seenKey) bool {
	return !entry.At.After(s.At)
}

type SnoozeResult struct {
	Project string   `json:"project"`
	Job     string   `json:"job"`
	Snoozed []Snooze `json:"snoozed"`
}

func (a *App) snooze(args []string) (result, error) {
	f := newFlags("snooze")
	forText := f.String("for", "", "")
	reason := f.String("reason", "", "")
	aboveText := f.String("above", "", "")
	if err := f.parse(args, 2, 1<<20); err != nil {
		return result{}, err
	}
	if *forText == "" {
		return result{}, usageError("--for is required: how long the job's precheck must not hand these keys over again, such as 7d")
	}
	d, err := config.ParseDuration(*forText)
	if err != nil || d <= 0 {
		return result{}, usageError("--for: expected a duration such as 12h or 7d, got %q", *forText)
	}
	if d > snoozeMax {
		return result{}, usageError("--for: at most %s, got %q: snooze the key again when it comes back", config.FormatDuration(snoozeMax), *forText)
	}
	var above *int64
	if *aboveText != "" {
		n, err := strconv.ParseInt(*aboveText, 10, 64)
		if err != nil || n <= 0 {
			return result{}, usageError("--above: expected a positive count, got %q", *aboveText)
		}
		above = &n
	}
	why := strings.TrimSpace(*reason)
	if len(why) > reasonLimit {
		return result{}, usageError("--reason is %d bytes, over %d: a sentence", len(why), reasonLimit)
	}
	var keys []string
	for _, key := range f.positional[1:] {
		if key = strings.TrimSpace(key); key != "" && !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return result{}, usageError("give the keys to snooze, as the precheck passes them to ags seen")
	}
	store, err := a.store()
	if err != nil {
		return result{}, err
	}
	run, err := store.FindRun(f.positional[0])
	if err != nil {
		return result{}, failure(CodeNotFound, "%v in %s (a run started under another AGS_HOME is snoozed from with that AGS_HOME)", err, a.paths.RunsDir())
	}
	if err := a.refuseOtherJob(store, run); err != nil {
		return result{}, err
	}
	jobDir := store.JobStateDir(run)
	now := a.Now().UTC().Truncate(time.Second)
	seen, err := jobSeen(jobDir)
	if err != nil {
		return result{}, failure(CodeError, "%v", err)
	}
	res := SnoozeResult{Project: run.Project, Job: run.Job, Snoozed: []Snooze{}}
	err = updateSnoozed(jobDir, func(file snoozedFile) snoozedFile {
		pruneSnoozed(file, seen, now)
		for _, key := range keys {
			s := Snooze{At: now, Until: now.Add(d), Above: above, Run: run.ID, Reason: why}
			file.Keys[key] = s
			s.Key = key
			res.Snoozed = append(res.Snoozed, s)
		}
		return file
	})
	if err != nil {
		return result{}, failure(CodeError, "%v", err)
	}
	until := now.Add(d)
	a.logf("%s %s snoozed %s until %s", run.ID, run.Key(), strings.Join(keys, " "), until.Format(time.RFC3339))
	return result{data: res, text: fmt.Sprintf("%s: %d key(s) snoozed until %s\n", run.Key(), len(keys), until.Local().Format("2006-01-02 15:04"))}, nil
}

func jobSeen(jobDir string) (seenFile, error) {
	seen, err := readSeen(filepath.Join(jobDir, SeenFileName))
	if errors.Is(err, fs.ErrNotExist) {
		return seenFile{Keys: map[string]seenKey{}}, nil
	}
	return seen, err
}

func (s Snooze) CameBack(key string, seen seenFile) bool {
	entry, ok := seen.Keys[key]
	return ok && !s.Covers(entry)
}

func pruneSnoozed(file snoozedFile, seen seenFile, now time.Time) {
	for key, s := range file.Keys {
		_, known := seen.Keys[key]
		if s.CameBack(key, seen) || (!s.ActiveAt(now) && !known) {
			delete(file.Keys, key)
		}
	}
}

func readSnoozed(jobDir string) (snoozedFile, error) {
	path := filepath.Join(jobDir, SnoozedFileName)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return snoozedFile{Keys: map[string]Snooze{}}, nil
	}
	if err != nil {
		return snoozedFile{}, err
	}
	var file snoozedFile
	if err := json.Unmarshal(data, &file); err != nil {
		return snoozedFile{}, errors.New(path + ": " + err.Error())
	}
	if file.Keys == nil {
		file.Keys = map[string]Snooze{}
	}
	return file, nil
}

func updateSnoozed(jobDir string, change func(snoozedFile) snoozedFile) error {
	if err := os.MkdirAll(jobDir, 0o700); err != nil {
		return err
	}
	lock, err := os.Open(jobDir)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	file, err := readSnoozed(jobDir)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(change(file), "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(filepath.Join(jobDir, SnoozedFileName), append(data, '\n'), 0o600)
}

func ActiveSnoozes(jobDir string, now time.Time) ([]Snooze, error) {
	file, err := readSnoozed(jobDir)
	if err != nil {
		return nil, err
	}
	seen, err := jobSeen(jobDir)
	if err != nil {
		return nil, err
	}
	var out []Snooze
	for key, s := range file.Keys {
		if s.ActiveAt(now) && !s.CameBack(key, seen) {
			s.Key = key
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Until.Equal(out[j].Until) {
			return out[i].Until.Before(out[j].Until)
		}
		return out[i].Key < out[j].Key
	})
	return out, nil
}

func snoozesOf(jobDir, runID string, now time.Time) []Snooze {
	active, _ := ActiveSnoozes(jobDir, now)
	var out []Snooze
	for _, s := range active {
		if s.Run == runID {
			out = append(out, s)
		}
	}
	return out
}

type SnoozesView struct {
	Project string `json:"project"`
	Job     string `json:"job"`
	Snooze
}

func (a *App) snoozes(args []string) (result, error) {
	f := newFlags("snoozes")
	if err := f.parse(args, 0, 1); err != nil {
		return result{}, err
	}
	var project, job string
	if len(f.positional) == 1 {
		project, job = splitTarget(f.positional[0])
	}
	dirs, err := filepath.Glob(filepath.Join(a.paths.JobsDir(), "*", "*", SnoozedFileName))
	if err != nil {
		return result{}, err
	}
	now := a.Now()
	views := []SnoozesView{}
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "JOB\tKEY\tUNTIL\tABOVE\tRUN\tREASON")
	for _, file := range dirs {
		jobDir := filepath.Dir(file)
		p, j := filepath.Base(filepath.Dir(jobDir)), filepath.Base(jobDir)
		if (project != "" && p != project) || (job != "" && j != job) {
			continue
		}
		active, err := ActiveSnoozes(jobDir, now)
		if err != nil {
			return result{}, failure(CodeError, "%v", err)
		}
		for _, s := range active {
			views = append(views, SnoozesView{Project: p, Job: j, Snooze: s})
			fmt.Fprintf(w, "%s/%s\t%s\t%s\t%s\t%s\t%s\n", p, j, oneLine(s.Key), s.Until.Local().Format("2006-01-02 15:04"), s.AboveText(), s.Run, orDash(oneLine(s.Reason)))
		}
	}
	w.Flush()
	if len(views) == 0 {
		return result{data: views, text: "no active snooze\n"}, nil
	}
	return result{data: views, text: b.String()}, nil
}

func (s Snooze) AboveText() string {
	if s.Above == nil {
		return "-"
	}
	return strconv.FormatInt(*s.Above, 10)
}
