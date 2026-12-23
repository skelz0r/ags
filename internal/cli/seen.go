package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/skelz0r/ags/internal/config"
)

const SeenFileName = "ags-seen.json"

type seenFile struct {
	Keys map[string]seenKey `json:"keys"`
}

type seenKey struct {
	At    time.Time  `json:"at"`
	Until *time.Time `json:"until,omitempty"`
}

type SeenResult struct {
	New []string `json:"new"`
}

func (a *App) seen(args []string) (result, error) {
	f := newFlags("seen")
	ttlText := f.String("ttl", "", "")
	counted := f.Bool("counted", false, "")
	if err := f.parse(args, 0, 1<<20); err != nil {
		return result{}, err
	}
	var ttl time.Duration
	if *ttlText != "" {
		d, err := config.ParseDuration(*ttlText)
		if err != nil || d <= 0 {
			return result{}, usageError("--ttl: expected a duration such as 12h or 30d, got %q", *ttlText)
		}
		ttl = d
	}
	jobDir, stagedDir := a.Getenv("AGS_JOB_STATE_DIR"), a.Getenv("AGS_STAGED_STATE_DIR")
	if jobDir == "" || stagedDir == "" {
		return result{}, usageError("ags seen runs inside a precheck or command started by ags: AGS_JOB_STATE_DIR and AGS_STAGED_STATE_DIR are not set")
	}
	keys := f.positional
	if len(keys) == 0 {
		scanner := bufio.NewScanner(a.Stdin)
		scanner.Buffer(make([]byte, 64*1024), 1024*1024)
		for scanner.Scan() {
			keys = append(keys, scanner.Text())
		}
		if err := scanner.Err(); err != nil {
			return result{}, failure(CodeError, "reading keys from stdin: %v", err)
		}
	}

	stagedPath := filepath.Join(stagedDir, SeenFileName)
	file, err := readSeen(stagedPath)
	if errors.Is(err, fs.ErrNotExist) {
		file, err = readSeen(filepath.Join(jobDir, SeenFileName))
	}
	if errors.Is(err, fs.ErrNotExist) {
		file, err = seenFile{Keys: map[string]seenKey{}}, nil
	}
	if err != nil {
		return result{}, failure(CodeError, "%v", err)
	}

	snoozed, err := readSnoozed(jobDir)
	if err != nil {
		return result{}, failure(CodeError, "%v", err)
	}

	now := a.Now().UTC().Truncate(time.Second)
	endedEarly := map[string]bool{}
	for key, s := range snoozed.Keys {
		if s.CameBack(key, file) {
			endedEarly[key] = s.ActiveAt(now)
			delete(snoozed.Keys, key)
		}
	}

	expired := map[string]bool{}
	for key, entry := range file.Keys {
		if entry.Until != nil && !now.Before(*entry.Until) {
			expired[key] = true
			if !endedEarly[key] {
				delete(file.Keys, key)
			}
		}
	}
	res := SeenResult{New: []string{}}
	for _, line := range keys {
		line = strings.TrimSpace(line)
		key, count, err := seenLine(line, *counted)
		if err != nil {
			return result{}, err
		}
		if key == "" {
			continue
		}
		snooze, isSnoozed := snoozed.Keys[key]
		if isSnoozed && snooze.HoldsAt(now, count) {
			continue
		}
		if entry, ok := file.Keys[key]; ok && !expired[key] && !(isSnoozed && snooze.Covers(entry)) {
			continue
		}
		entry := seenKey{At: now}
		if isSnoozed && !entry.At.After(snooze.At) {
			entry.At = snooze.At.Add(time.Second)
		}
		if ttl > 0 {
			until := entry.At.Add(ttl)
			entry.Until = &until
		}
		file.Keys[key] = entry
		delete(expired, key)
		res.New = append(res.New, line)
	}
	if err := writeSeen(stagedPath, file); err != nil {
		return result{}, failure(CodeError, "%v", err)
	}
	text := ""
	if len(res.New) > 0 {
		text = strings.Join(res.New, "\n") + "\n"
	}
	return result{data: res, text: text, verbatim: true}, nil
}

func readSeen(path string) (seenFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return seenFile{}, err
	}
	var file seenFile
	if err := json.Unmarshal(data, &file); err != nil {
		return seenFile{}, errors.New(path + ": " + err.Error())
	}
	if file.Keys == nil {
		file.Keys = map[string]seenKey{}
	}
	return file, nil
}

func writeSeen(path string, file seenFile) error {
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".ags-seen-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func seenLine(line string, counted bool) (string, *int64, error) {
	if !counted || line == "" {
		return line, nil, nil
	}
	cut := strings.LastIndexAny(line, " \t")
	if cut < 0 {
		return "", nil, usageError("--counted: expected \"<key> <count>\", got %q", line)
	}
	n, err := strconv.ParseInt(line[cut+1:], 10, 64)
	if err != nil {
		return "", nil, usageError("--counted: expected a whole count after the key, got %q", line)
	}
	return strings.TrimSpace(line[:cut]), &n, nil
}
