package daemon_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
)

func expectStatuses(t *testing.T, runs []Run, expected string) {
	t.Helper()
	if got := strings.Join(Statuses(runs), ","); got != expected {
		t.Fatalf("expected %s, got %s", expected, got)
	}
}

func TestAJobPausedWhileItsProjectIsBeingLoadedRunsNoMore(t *testing.T) {
	w := New(t)
	w.SharedFile(everyMinute)
	w.LocalFile("jobs: {}\n")
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)

	paused := filepath.Join(w.Root, "paused.yml")
	w.Write(paused, everyMinute+"    enabled: false\n")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(w.Root, "slow-git")
	w.Write(filepath.Join(bin, "git"), fmt.Sprintf("#!/bin/sh\nif [ -e '%[1]s' ]; then mv '%[1]s' '%[2]s'; fi\nexec '%[3]s' \"$@\"\n", paused, filepath.Join(w.ProjectDir, ".ags.yml"), git))
	if err := os.Chmod(filepath.Join(bin, "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	w.LocalFile("timezone: Europe/Paris\n")
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 2, 0), 30*time.Second)

	if present(paused) {
		t.Fatal("the pause was not written during the load")
	}
	expectStatuses(t, w.Runs(), "succeeded,skipped (paused) x2")
}
