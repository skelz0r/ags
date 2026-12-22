package daemon_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
	"github.com/skelz0r/ags/internal/state"
)

const dailyAudit = `version: 1
timezone: Europe/Paris
jobs:
  audit:
    schedule: "0 9 * * *"
    prompt: Audit.
`

func otherProcess(t *testing.T) int {
	t.Helper()
	other := exec.Command("sleep", "60")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		other.Process.Kill()
		other.Wait()
	})
	return other.Process.Pid
}

func runLeftRunning(w *World, startedAt time.Time, pid int, identity string) {
	w.T.Helper()
	const id = "20261018T070000Z-abcdef"
	run := map[string]any{"id": id, "project": "proj", "job": "audit", "trigger": "schedule", "status": "running",
		"scheduled_for": At(18, 9, 0, 0), "started_at": startedAt, "owner_pid": pid, "command": "record"}
	if identity != "" {
		run["owner_identity"] = identity
	}
	data, err := json.Marshal(run)
	if err != nil {
		w.T.Fatal(err)
	}
	w.Write(filepath.Join(w.Paths.RunsDir(), "proj", "audit", id, "run.json"), string(data))
}

func TestARunWhosePIDWasTakenByAnotherProcessIsClosedAndTheNextOccurrenceRuns(t *testing.T) {
	for name, identity := range map[string]string{
		"recorded with the identity of its owner": "another process",
		"recorded by a version without identity":  "",
	} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			w.SharedFile(dailyAudit)
			w.Register()
			w.Tick(w.Daemon(), At(18, 9, 0, 0))
			runLeftRunning(w, At(18, 9, 0, 0), otherProcess(t), identity)

			restarted := w.Daemon()
			w.TickEvery(restarted, At(19, 8, 58, 0), At(19, 9, 1, 0), 30*time.Second)

			if got := Statuses(w.Runs()); strings.Join(got, ",") != "failed (interrupted),succeeded" {
				t.Fatalf("expected the lost run closed and the next occurrence run, got %v", got)
			}
		})
	}
}

func TestARunRecordsTheIdentityOfItsOwner(t *testing.T) {
	w := New(t)
	w.SharedFile(dailyAudit)
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 8, 59, 30), At(19, 9, 0, 0), 30*time.Second)

	data, err := os.ReadFile(filepath.Join(w.Paths.RunsDir(), "proj", "audit", w.Runs()[0].ID, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	var run state.Run
	if err := json.Unmarshal(data, &run); err != nil {
		t.Fatal(err)
	}
	if run.OwnerPID != os.Getpid() || run.OwnerIdentity == "" || run.OwnerIdentity != state.ProcessIdentity(os.Getpid()) {
		t.Fatalf("expected the identity of this process, got pid %d identity %q", run.OwnerPID, run.OwnerIdentity)
	}
}

func TestAManualRunIsNotRefusedForARunWhosePIDWasTakenByAnotherProcess(t *testing.T) {
	w := New(t)
	w.SharedFile(dailyAudit)
	w.Register()
	runLeftRunning(w, At(18, 9, 0, 0), otherProcess(t), "another process")

	if res := w.CLI("run", "proj/audit"); res.Exit != 0 {
		t.Fatalf("expected the manual run to go through, got %d %s", res.Exit, res.Stderr)
	}
}

func TestARunStillGoingIsSeenAsRunningAfterADaemonRestart(t *testing.T) {
	pid := otherProcess(t)
	for name, owner := range map[string]struct {
		identity  string
		startedAt time.Time
	}{
		"recorded with the identity of its owner": {state.ProcessIdentity(pid), At(18, 9, 0, 0)},
		"recorded by a version without identity":  {"", time.Now()},
	} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			w.SharedFile(dailyAudit)
			w.Register()
			w.Tick(w.Daemon(), At(18, 9, 0, 0))
			runLeftRunning(w, owner.startedAt, pid, owner.identity)

			restarted := w.Daemon()
			w.TickEvery(restarted, At(19, 8, 58, 0), At(19, 9, 1, 0), 30*time.Second)

			if got := Statuses(w.Runs()); strings.Join(got, ",") != "running,skipped (overlap)" {
				t.Fatalf("expected the run left alone and the next occurrence skipped for overlap, got %v", got)
			}
			if res := w.CLI("run", "proj/audit"); res.Exit == 0 || !strings.Contains(res.Stderr, "already running") {
				t.Fatalf("expected a manual run refused, got %d %s", res.Exit, res.Stderr)
			}
		})
	}
}
