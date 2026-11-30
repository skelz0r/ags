package daemon_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
)

func handedOffWatch(t *testing.T) (*World, Run, time.Time) {
	t.Helper()
	ags := builtAgs(t)
	w := New(t)
	w.SharedFile(strings.Replace(seenWatch(ags), "timezone: Europe/Paris", "timezone: UTC", 1))
	w.Write("alerts", "ISSUE-1\nISSUE-2\n")
	hour := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	w.Now = hour.Add(-time.Hour)
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, hour.Add(-30*time.Second), hour.Add(30*time.Second), 30*time.Second)
	runs := w.Runs()
	if len(runs) != 1 || runs[0].Status != "succeeded" || !strings.Contains(promptOf(w, runs[0]), "ISSUE-1") {
		t.Fatalf("expected one hand-off of both alerts, got %v", Statuses(runs))
	}
	return w, runs[0], hour
}

func nextPrecheck(w *World, at time.Time, keys ...string) string {
	w.Now = at
	w.Env["AGS_JOB_STATE_DIR"] = filepath.Join(w.Paths.JobsDir(), "proj", "watch")
	w.Env["AGS_STAGED_STATE_DIR"] = filepath.Join(w.Root, "staged-"+at.Format("20060102T150405"))
	os.MkdirAll(w.Env["AGS_STAGED_STATE_DIR"], 0o700)
	defer func() {
		delete(w.Env, "AGS_JOB_STATE_DIR")
		delete(w.Env, "AGS_STAGED_STATE_DIR")
	}()
	return w.MustCLI(append([]string{"seen"}, keys...)...).Stdout
}

func TestASnoozedKeyStaysOutOfAgsSeenUntilItsSnoozeEnds(t *testing.T) {
	w, run, handedOff := handedOffWatch(t)
	w.Now = handedOff.Add(10 * time.Minute)
	w.MustCLI("snooze", run.ID, "ISSUE-1", "--for", "7d", "--reason", "noise, regresses on every deploy")
	if out := w.MustCLI("snoozes", "proj/watch").Stdout; !strings.Contains(out, "ISSUE-1") || !strings.Contains(out, run.ID) {
		t.Fatalf("expected the job's active snooze listed with its run, got:\n%s", out)
	}
	if out := w.MustCLI("show", run.ID).Stdout; !strings.Contains(out, "snoozed   ISSUE-1 until") {
		t.Fatalf("expected the run to show the snooze its agent set, got:\n%s", out)
	}

	if out := nextPrecheck(w, handedOff.Add(24*time.Hour), "ISSUE-1", "ISSUE-2", "ISSUE-3"); out != "ISSUE-3\n" {
		t.Fatalf("expected only the new alert within the snooze, got %q", out)
	}
	if out := nextPrecheck(w, handedOff.Add(8*24*time.Hour), "ISSUE-1", "ISSUE-2"); out != "ISSUE-1\n" {
		t.Fatalf("expected the snoozed alert back once the snooze ended, the other one still seen, got %q", out)
	}
}

func TestASnoozedKeyIsHeldBackFromTheNextRealPrecheck(t *testing.T) {
	w, run, handedOff := handedOffWatch(t)
	w.Now = handedOff.Add(10 * time.Minute)
	w.MustCLI("snooze", run.ID, "ISSUE-3", "--for", "7d")
	w.Write("alerts", "ISSUE-1\nISSUE-2\nISSUE-3\nISSUE-4\n")
	d := w.Daemon()
	next := handedOff.Add(time.Hour)
	w.TickEvery(d, next.Add(-30*time.Second), next.Add(30*time.Second), 30*time.Second)

	runs := w.Runs()
	if prompt := promptOf(w, runs[0]); len(runs) != 2 || !strings.Contains(prompt, "ISSUE-4") || strings.Contains(prompt, "ISSUE-3") {
		t.Fatalf("expected the next run to hand over the new alert without the snoozed one, got %v:\n%s", Statuses(runs), prompt)
	}
}

func TestASnoozeOfAnUnknownRunIsRefused(t *testing.T) {
	_, run, _ := handedOffWatch(t)
	other := New(t)
	for _, id := range []string{"20261019-nope", run.ID} {
		if res := other.CLI("snooze", id, "ISSUE-1", "--for", "7d"); res.Exit == 0 || !strings.Contains(res.Stderr, "not found") {
			t.Fatalf("expected %s refused under another AGS_HOME, got %+v", id, res)
		}
	}
}
