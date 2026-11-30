package daemon_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
)

const outageWatch = `version: 1
timezone: Europe/Paris
jobs:
  watch:
    schedule: "*/5 * * * *"
    prompt: Watch.
    outage_tolerance: 10m
    precheck: 'echo seen > "$AGS_STAGED_STATE_DIR/cursor"; if [ -f down ]; then echo "rollbar 503"; exit 75; fi; echo nothing new; exit 1'
`

func TestAnOutageShorterThanItsToleranceIsAQuietSkip(t *testing.T) {
	w := New(t)
	w.SharedFile(outageWatch)
	w.Write("down", "")
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 7, 59, 0))
	w.TickEvery(d, At(19, 8, 0, 0), At(19, 8, 5, 0), time.Minute)

	runs := w.Runs()
	if got := Statuses(runs); strings.Join(got, ",") != "skipped (unavailable) x2" {
		t.Fatalf("expected two quiet skips, got %v", got)
	}
	if runs[0].Reason != "unavailable: rollbar 503" {
		t.Fatalf("expected the outage kept as the reason, got %q", runs[0].Reason)
	}
	if n := len(w.Notes.Notes); n != 0 {
		t.Fatalf("an outage within its tolerance notifies nothing, got %d notifications", n)
	}
	if _, err := os.Stat(filepath.Join(w.Paths.JobsDir(), "proj", "watch", "cursor")); err == nil {
		t.Fatalf("a precheck that could not read its source must not move its state on")
	}
}

func TestAnOutageLastingPastItsToleranceIsAPrecheckError(t *testing.T) {
	w := New(t)
	w.SharedFile(outageWatch)
	w.Write("down", "")
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 7, 59, 0))
	w.TickEvery(d, At(19, 8, 0, 0), At(19, 8, 15, 0), time.Minute)

	runs := w.Runs()
	if got := Statuses(runs); strings.Join(got, ",") != "skipped (unavailable) x2,precheck_error (precheck unavailable for 10m),precheck_error (precheck unavailable for 15m)" {
		t.Fatalf("expected two skips then errors from 08:10, got %v", got)
	}
	if runs[1].Reason != "precheck unavailable for 10m: rollbar 503" {
		t.Fatalf("expected the reason to say how long it lasted, got %q", runs[1].Reason)
	}
	if w.Notes.Count("precheck_error") != 2 {
		t.Fatalf("expected each precheck error past the tolerance notified")
	}
}

func TestAnOutageCountsFromAgainOnceThePrecheckWorkedInBetween(t *testing.T) {
	w := New(t)
	w.SharedFile(outageWatch)
	w.Write("down", "")
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 7, 59, 0))
	w.TickEvery(d, At(19, 8, 0, 0), At(19, 8, 5, 0), time.Minute)
	os.Remove(filepath.Join(w.ProjectDir, "down"))
	w.TickEvery(d, At(19, 8, 6, 0), At(19, 8, 10, 0), time.Minute)
	w.Write("down", "")
	w.TickEvery(d, At(19, 8, 11, 0), At(19, 8, 20, 0), time.Minute)

	if got := Statuses(w.Runs()); strings.Join(got, ",") != "skipped (unavailable) x2,skipped (precheck),skipped (unavailable) x2" {
		t.Fatalf("expected the second outage to start its own tolerance, got %v", got)
	}
}

func TestAnOutageAfterACrashDoesNotTellDoctorThePrecheckRecovered(t *testing.T) {
	w := New(t)
	w.SharedFile(watchJob("*/5 * * * *", `if [ -f broken ]; then echo boom >&2; exit 2; fi; echo "rollbar 503"; exit 75`))
	w.Write("broken", "")
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 7, 59, 0))
	w.TickEvery(d, At(19, 8, 0, 0), At(19, 8, 1, 0), time.Minute)
	os.Remove(filepath.Join(w.ProjectDir, "broken"))
	w.TickEvery(d, At(19, 8, 4, 0), At(19, 8, 6, 0), time.Minute)

	var doctor []struct {
		Name string `json:"name"`
		OK   bool   `json:"ok"`
	}
	w.CLI("doctor", "--json").Decode(t, &doctor)
	for _, c := range doctor {
		if c.Name == "precheck proj/watch" && !c.OK {
			return
		}
	}
	t.Fatalf("expected doctor to keep reporting the crash: an outage skip is no recovery")
}

func TestOutageSkipsFoldIntoOneEntryWhateverTheirDetail(t *testing.T) {
	w := New(t)
	w.SharedFile(watchJob("*/5 * * * *", `echo "rollbar $(date +%N)"; exit 75`))
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 7, 59, 0))
	w.TickEvery(d, At(19, 8, 0, 0), At(19, 8, 15, 0), time.Minute)

	runs := w.Runs()
	if len(runs) != 1 || runs[0].SkippedCount != 4 {
		t.Fatalf("expected one entry for the four outage skips, so they never push an open problem out of the inbox's window, got %v", Statuses(runs))
	}
}

func TestAChangedPrecheckStartsANewOutage(t *testing.T) {
	w := New(t)
	w.SharedFile(outageWatch)
	w.Write("down", "")
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 7, 59, 0))
	w.TickEvery(d, At(19, 8, 0, 0), At(19, 8, 5, 0), time.Minute)
	w.LocalFile("jobs:\n  watch:\n    precheck: 'echo \"sentry 502\"; exit 75'\n")
	w.TickEvery(d, At(19, 8, 6, 0), At(19, 8, 10, 0), time.Minute)

	if runs := w.Runs(); runs[0].Status != "skipped" {
		t.Fatalf("expected the new precheck's outage to start its own tolerance at 08:10, got %v", Statuses(runs))
	}
}
