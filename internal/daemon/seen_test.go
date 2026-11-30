package daemon_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
)

var (
	agsBinaryOnce sync.Once
	agsBinary     string
	agsBinaryErr  error
)

func builtAgs(t *testing.T) string {
	t.Helper()
	agsBinaryOnce.Do(func() {
		dir, err := os.MkdirTemp("", "ags-bin-")
		if err != nil {
			agsBinaryErr = err
			return
		}
		agsBinary = filepath.Join(dir, "ags")
		out, err := exec.Command("go", "build", "-o", agsBinary, "github.com/skelz0r/ags/cmd/ags").CombinedOutput()
		if err != nil {
			agsBinaryErr = err
			t.Logf("%s", out)
		}
	})
	if agsBinaryErr != nil {
		t.Fatalf("building ags: %v", agsBinaryErr)
	}
	return agsBinary
}

func seenWatch(ags string) string {
	return `version: 1
timezone: Europe/Paris
jobs:
  watch:
    schedule: "0 * * * *"
    command: dispatch
    precheck: 'new=$(` + ags + ` seen < alerts) && test -n "$new" && echo "$new"'
    prompt: |
      Handle these alerts:
      {precheck.output}
`
}

func TestSeenHandsEachAlertOverOnceTheRunWentThrough(t *testing.T) {
	ags := builtAgs(t)
	w := New(t)
	w.SharedFile(seenWatch(ags))
	w.Write("alerts", "CVE-2026-1\nCVE-2026-2\n")
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 30), 30*time.Second)
	w.Write("alerts", "CVE-2026-1\nCVE-2026-2\nCVE-2026-3\n")
	w.TickEvery(d, At(19, 10, 59, 30), At(19, 11, 0, 30), 30*time.Second)

	runs := w.Runs()
	if got := Statuses(runs); strings.Join(got, ",") != "succeeded,succeeded" {
		t.Fatalf("expected two runs, got %v", got)
	}
	if prompt := promptOf(w, runs[0]); !strings.Contains(prompt, "CVE-2026-3") || strings.Contains(prompt, "CVE-2026-1") {
		t.Fatalf("expected only the new alert handed over the second time, got:\n%s", prompt)
	}
}

func TestSeenForgetsWhatAFailedRunMarked(t *testing.T) {
	ags := builtAgs(t)
	w := New(t)
	w.SharedFile(seenWatch(ags))
	w.Write("alerts", "CVE-2026-1\n")
	w.Write("fail", "")
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 30), 30*time.Second)
	os.Remove(filepath.Join(w.ProjectDir, "fail"))
	w.TickEvery(d, At(19, 10, 59, 30), At(19, 11, 0, 30), 30*time.Second)

	runs := w.Runs()
	if got := Statuses(runs); strings.Join(got, ",") != "failed (exit 1),succeeded" {
		t.Fatalf("expected the failed hand-off then a retry, got %v", got)
	}
	if prompt := promptOf(w, runs[0]); !strings.Contains(prompt, "CVE-2026-1") {
		t.Fatalf("expected the alert of the failed run handed over again, got:\n%s", prompt)
	}
}

func TestSeenLetsAKeyComeBackOnceItsTTLIsOver(t *testing.T) {
	w := New(t)
	w.Env["AGS_JOB_STATE_DIR"] = filepath.Join(w.Root, "job")
	w.Env["AGS_STAGED_STATE_DIR"] = filepath.Join(w.Root, "staged")
	os.MkdirAll(w.Env["AGS_JOB_STATE_DIR"], 0o700)
	os.MkdirAll(w.Env["AGS_STAGED_STATE_DIR"], 0o700)

	if out := w.MustCLI("seen", "--ttl", "1d", "a", "b").Stdout; out != "a\nb\n" {
		t.Fatalf("expected both keys new, got %q", out)
	}
	w.Now = w.Now.Add(12 * time.Hour)
	if out := w.MustCLI("seen", "--ttl", "1d", "a", "c").Stdout; out != "c\n" {
		t.Fatalf("expected only c new within the day, got %q", out)
	}
	w.Now = w.Now.Add(13 * time.Hour)
	if out := w.MustCLI("seen", "--ttl", "1d", "a", "b", "c").Stdout; out != "a\nb\n" {
		t.Fatalf("expected a and b back after a day, c still seen, got %q", out)
	}
}

func TestSeenRefusesToRunOutsideAJob(t *testing.T) {
	w := New(t)
	if res := w.CLI("seen", "a"); res.Exit != 2 || !strings.Contains(res.Stderr, "AGS_JOB_STATE_DIR") {
		t.Fatalf("expected a usage error outside a run, got %+v", res)
	}
}
