package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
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
	for key, entry := range file.Keys {
		if entry.Until != nil && !now.Before(*entry.Until) {
			delete(file.Keys, key)
		}
	}
	res := SeenResult{New: []string{}}
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		snooze, isSnoozed := snoozed.Keys[key]
		if isSnoozed && snooze.ActiveAt(now) {
			continue
		}
		if entry, ok := file.Keys[key]; ok && !(isSnoozed && snooze.Covers(entry)) {
			continue
		}
		entry := seenKey{At: now}
		if ttl > 0 {
			until := now.Add(ttl)
			entry.Until = &until
		}
		file.Keys[key] = entry
		res.New = append(res.New, key)
	}
	if err := writeSeen(stagedPath, file); err != nil {
		return result{}, failure(CodeError, "%v", err)
	}
	text := ""
	if len(res.New) > 0 {
		text = strings.Join(res.New, "\n") + "\n"
	}
	return result{data: res, text: text}, nil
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
