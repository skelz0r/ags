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

func nextPrecheckThatGoesThrough(w *World, at time.Time, keys ...string) string {
	w.Now = at
	w.Env["AGS_JOB_STATE_DIR"] = filepath.Join(w.Paths.JobsDir(), "proj", "watch")
	w.Env["AGS_STAGED_STATE_DIR"] = filepath.Join(w.Root, "staged-"+at.Format("20060102T150405"))
	os.MkdirAll(w.Env["AGS_STAGED_STATE_DIR"], 0o700)
	defer func() {
		delete(w.Env, "AGS_JOB_STATE_DIR")
		delete(w.Env, "AGS_STAGED_STATE_DIR")
	}()
	out := w.MustCLI(append([]string{"seen"}, keys...)...).Stdout
	os.Rename(filepath.Join(w.Env["AGS_STAGED_STATE_DIR"], "ags-seen.json"), filepath.Join(w.Env["AGS_JOB_STATE_DIR"], "ags-seen.json"))
	return out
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

	if out := nextPrecheckThatGoesThrough(w, handedOff.Add(24*time.Hour), "ISSUE-1", "ISSUE-2", "ISSUE-3"); out != "ISSUE-3\n" {
		t.Fatalf("expected only the new alert within the snooze, got %q", out)
	}
	if out := nextPrecheckThatGoesThrough(w, handedOff.Add(8*24*time.Hour), "ISSUE-1", "ISSUE-2"); out != "ISSUE-1\n" {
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

func TestASnoozedKeyComesBackEarlyOnceItsCountPassesTheThreshold(t *testing.T) {
	w, run, handedOff := handedOffWatch(t)
	w.Now = handedOff.Add(10 * time.Minute)
	w.MustCLI("snooze", run.ID, "ISSUE-1", "--for", "7d", "--above", "1000")

	if out := nextPrecheckThatGoesThrough(w, handedOff.Add(time.Hour), "--counted", "ISSUE-1 120", "ISSUE-2 5"); out != "" {
		t.Fatalf("expected nothing below the threshold, got %q", out)
	}
	if out := nextPrecheckThatGoesThrough(w, handedOff.Add(2*time.Hour), "--counted", "ISSUE-1 1500", "ISSUE-2 5"); out != "ISSUE-1 1500\n" {
		t.Fatalf("expected the snoozed key back with its count once past the threshold, got %q", out)
	}
	if out := nextPrecheckThatGoesThrough(w, handedOff.Add(3*time.Hour), "--counted", "ISSUE-1 1600"); out != "" {
		t.Fatalf("expected the key handed over once only after it came back, got %q", out)
	}
	if out := w.MustCLI("snoozes", "proj/watch").Stdout; strings.Contains(out, "ISSUE-1") {
		t.Fatalf("expected a snooze ended by its count no longer listed, got:\n%s", out)
	}
}

func TestAKeyBackInTheSecondOfItsSnoozeIsHandedOverOnce(t *testing.T) {
	w, run, handedOff := handedOffWatch(t)
	w.Now = handedOff.Add(10 * time.Minute)
	w.MustCLI("snooze", run.ID, "ISSUE-1", "--for", "7d", "--above", "1000")

	if out := nextPrecheckThatGoesThrough(w, w.Now, "--counted", "ISSUE-1 1500"); out != "ISSUE-1 1500\n" {
		t.Fatalf("expected the key back past its threshold, got %q", out)
	}
	if out := nextPrecheckThatGoesThrough(w, w.Now, "--counted", "ISSUE-1 1600"); out != "" {
		t.Fatalf("expected the key handed over once, even within the second of its snooze, got %q", out)
	}
}

func TestASnoozeOverOnceItsKeyCameBackNoLongerHoldsItAfterItsTTL(t *testing.T) {
	w, run, handedOff := handedOffWatch(t)
	w.Now = handedOff.Add(10 * time.Minute)
	w.MustCLI("snooze", run.ID, "ISSUE-1", "--for", "7d", "--above", "1000")

	if out := nextPrecheckThatGoesThrough(w, handedOff.Add(time.Hour), "--ttl", "1d", "--counted", "ISSUE-1 1500"); out != "ISSUE-1 1500\n" {
		t.Fatalf("expected the key back past its threshold, got %q", out)
	}
	if out := nextPrecheckThatGoesThrough(w, handedOff.Add(26*time.Hour), "--ttl", "1d", "--counted", "ISSUE-1 120"); out != "ISSUE-1 120\n" {
		t.Fatalf("expected the key back after its TTL, its snooze over since it came back, got %q", out)
	}
}

func TestASnoozeOverOnceItsKeyCameBackStaysOverWhenTheKeyGoesQuietPastItsTTL(t *testing.T) {
	w, run, handedOff := handedOffWatch(t)
	w.Now = handedOff.Add(10 * time.Minute)
	w.MustCLI("snooze", run.ID, "ISSUE-1", "--for", "7d", "--above", "1000")

	if out := nextPrecheckThatGoesThrough(w, handedOff.Add(time.Hour), "--ttl", "1d", "--counted", "ISSUE-1 1500"); out != "ISSUE-1 1500\n" {
		t.Fatalf("expected the key back past its threshold, got %q", out)
	}
	if out := nextPrecheckThatGoesThrough(w, handedOff.Add(26*time.Hour), "--ttl", "1d", "--counted", "ISSUE-9 1"); out != "ISSUE-9 1\n" {
		t.Fatalf("expected only the other key while ISSUE-1 is quiet, got %q", out)
	}
	if out := w.MustCLI("snoozes", "proj/watch").Stdout; strings.Contains(out, "ISSUE-1") {
		t.Fatalf("expected the ended snooze still not listed, got:\n%s", out)
	}
	if out := nextPrecheckThatGoesThrough(w, handedOff.Add(27*time.Hour), "--ttl", "1d", "--counted", "ISSUE-1 120"); out != "ISSUE-1 120\n" {
		t.Fatalf("expected the key handed over when it recurs, its snooze over since it came back, got %q", out)
	}
	if out := nextPrecheckThatGoesThrough(w, handedOff.Add(28*time.Hour), "--ttl", "1d", "--counted", "ISSUE-1 130"); out != "" {
		t.Fatalf("expected the key handed over once within its new TTL, got %q", out)
	}
}

func TestASnoozeNeverLastsMoreThanNinetyDays(t *testing.T) {
	w, run, _ := handedOffWatch(t)
	if res := w.CLI("snooze", run.ID, "ISSUE-1", "--for", "91d"); res.Exit != 2 || !strings.Contains(res.Stderr, "at most 90d") {
		t.Fatalf("expected a snooze over 90 days refused, got %+v", res)
	}
	if res := w.CLI("snooze", run.ID, "ISSUE-1", "--for", "213504d"); res.Exit != 2 {
		t.Fatalf("expected a number of days too large to count refused, got %+v", res)
	}
	w.MustCLI("snooze", run.ID, "ISSUE-1", "--for", "90d")
}
