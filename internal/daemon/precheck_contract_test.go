package daemon_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
)

func TestAJobGivesItsPrecheckMoreTimeThanTheMachineDefault(t *testing.T) {
	w := New(t)
	w.SharedFile(weeklyAudit("    precheck: sleep 2\n    precheck_timeout: 10s\n"))
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 9, 29, 40))
	w.Tick(d, At(19, 9, 30, 10))
	d.Wait()

	if got := Statuses(w.Runs()); strings.Join(got, ",") != "succeeded" {
		t.Fatalf("expected the 2 s precheck to pass under a 10 s job timeout though the machine allows 1 s, got %v", got)
	}
}

func TestAPrecheckKnowsItsDeadline(t *testing.T) {
	w := New(t)
	w.SharedFile(weeklyAudit(`    precheck: 'echo "left $(( AGS_PRECHECK_DEADLINE - $(date +%s) ))"; exit 1'` + "\n    precheck_timeout: 45s\n"))
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 9, 29, 40))
	w.Tick(d, At(19, 9, 30, 10))
	d.Wait()

	reason := w.Runs()[0].Reason
	left, err := strconv.Atoi(strings.TrimPrefix(reason, "precheck: left "))
	if err != nil || left < 43 || left > 45 {
		t.Fatalf("expected about 45 s left at the start of the precheck, got %q", reason)
	}
}

func TestAJobPrecheckTimeoutIsValidated(t *testing.T) {
	w := New(t)
	w.SharedFile(weeklyAudit("    precheck: 'true'\n    precheck_timeout: soon\n"))
	if res := w.CLI("validate", w.ProjectDir); res.Exit != 2 || !strings.Contains(res.Stdout+res.Stderr, `precheck_timeout: invalid duration "soon"`) {
		t.Fatalf("expected validate to refuse the precheck_timeout, got %+v", res)
	}
}

func TestAPrecheckKilledByItsTimeoutLeavesItsLastStepInTheLog(t *testing.T) {
	w := New(t)
	w.SharedFile(weeklyAudit(`    precheck: 'echo "fetching feeds" >> "$AGS_PRECHECK_LOG"; echo "fetching advisories" >> "$AGS_PRECHECK_LOG"; sleep 5'` + "\n"))
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 9, 29, 40))
	w.Tick(d, At(19, 9, 30, 10))
	d.Wait()

	runs := w.Runs()
	if runs[0].Status != "precheck_error" || runs[0].Reason != "precheck timeout after 1s" {
		t.Fatalf("expected a timeout, got %+v", runs[0])
	}
	if log := w.Show(runs[0].ID)["precheck_log"]; log != "fetching feeds\nfetching advisories\n" {
		t.Fatalf("expected the steps written before the kill, got %q", log)
	}
}

func TestASkipThatCouldNotReadEverythingSaysSoApartFromItsReason(t *testing.T) {
	w := New(t)
	w.SharedFile(weeklyAudit(`    precheck: 'echo "time budget spent, 12 advisories left" >> "$AGS_PRECHECK_WARNINGS"; echo nothing new; exit 1'` + "\n"))
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 9, 29, 40))
	w.Tick(d, At(19, 9, 30, 10))
	d.Wait()

	run := w.Runs()[0]
	if run.Status != "skipped" || run.Reason != "precheck: nothing new" {
		t.Fatalf("expected a plain skip, got %+v", run)
	}
	show := w.Show(run.ID)
	if warnings, _ := show["warnings"].([]any); len(warnings) != 1 || warnings[0] != "time budget spent, 12 advisories left" {
		t.Fatalf("expected the warning recorded on the run, got %v", show["warnings"])
	}
	if text := w.MustCLI("show", run.ID).Stdout; !strings.Contains(text, "warning   time budget spent, 12 advisories left") {
		t.Fatalf("expected ags show to print the warning, got:\n%s", text)
	}
}

func TestSkipsWithWarningsAreNotFoldedWithCompleteSkips(t *testing.T) {
	w := New(t)
	w.SharedFile(watchJob("*/5 * * * *", `if [ -f partial ]; then echo x >> partial; echo "$(wc -l < partial | tr -d " ") left" >> "$AGS_PRECHECK_WARNINGS"; fi; echo nothing new; exit 1`))
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 7, 59, 0))
	w.TickEvery(d, At(19, 8, 0, 0), At(19, 8, 5, 0), time.Minute)
	w.Write("partial", "")
	w.TickEvery(d, At(19, 8, 6, 0), At(19, 8, 15, 0), time.Minute)

	runs := w.Runs()
	if got := Statuses(runs); strings.Join(got, ",") != "skipped (precheck) x2,skipped (precheck) x2" {
		t.Fatalf("expected two series of two skips, complete then partial, got %v", got)
	}
	if warnings, _ := w.Show(runs[0].ID)["warnings"].([]any); len(warnings) != 1 || warnings[0] != "2 left" {
		t.Fatalf("expected the partial series to keep the warning of its last occurrence, got %v", warnings)
	}
	if warnings := w.Show(runs[1].ID)["warnings"]; warnings != nil {
		t.Fatalf("expected the complete series without warning, got %v", warnings)
	}
}

func TestARunRecordsHowLongItsPrecheckTook(t *testing.T) {
	w := New(t)
	w.SharedFile(watchJob("*/5 * * * *", `if [ -f slow ]; then sleep 0.6; fi; exit 1`))
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 7, 59, 0))
	w.TickEvery(d, At(19, 8, 0, 0), At(19, 8, 4, 0), time.Minute)
	w.Write("slow", "")
	w.TickEvery(d, At(19, 8, 5, 0), At(19, 8, 5, 0), time.Minute)

	runs := w.Runs()
	seconds, _ := w.Show(runs[0].ID)["precheck_seconds"].(float64)
	if len(runs) != 1 || runs[0].SkippedCount != 2 || seconds < 0.6 || seconds > 1.5 {
		t.Fatalf("expected a folded series carrying its last precheck's duration, got %+v, %v s", runs, seconds)
	}
}

func TestThePrecheckTailKeepsTheLastErrorOfALongStderr(t *testing.T) {
	w := New(t)
	w.SharedFile(weeklyAudit(`    precheck: 'yes "retrying request" | head -c 80000 >&2; echo "fatal: API unavailable" >&2; exit 1'` + "\n"))
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 9, 29, 40))
	w.Tick(d, At(19, 9, 30, 10))
	d.Wait()

	run := w.Runs()[0]
	var stored struct {
		PrecheckTail string `json:"precheck_tail"`
	}
	data, _ := os.ReadFile(filepath.Join(w.Paths.RunsDir(), "proj", "audit", run.ID, "run.json"))
	json.Unmarshal(data, &stored)
	tail := stored.PrecheckTail
	if run.Status != "precheck_error" || !strings.HasSuffix(tail, "fatal: API unavailable") {
		t.Fatalf("expected the last stderr line in precheck_tail, got %s, tail ending %q", run.Status, tail[max(0, len(tail)-80):])
	}
}

func TestAPrecheckThatRemovesItsWarningsFileIsNotACleanSkip(t *testing.T) {
	w := New(t)
	w.SharedFile(weeklyAudit(`    precheck: 'rm "$AGS_PRECHECK_WARNINGS"; echo nothing new; exit 1'` + "\n"))
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 9, 29, 40))
	w.Tick(d, At(19, 9, 30, 10))
	d.Wait()

	if warnings, _ := w.Show(w.Runs()[0].ID)["warnings"].([]any); len(warnings) != 1 {
		t.Fatalf("expected a warning saying the warnings were lost, got %v", warnings)
	}
}
