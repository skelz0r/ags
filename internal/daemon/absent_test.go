package daemon_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
)

func absentBetween(w *World, from, to time.Time) {
	w.T.Helper()
	d := w.Daemon()
	w.Tick(d, from.Add(-30*time.Second))
	if err := os.Remove(filepath.Join(w.ProjectDir, ".ags.yml")); err != nil {
		w.T.Fatal(err)
	}
	for at := from; at.Before(to); at = at.Add(min(time.Hour, to.Sub(at))) {
		w.TickEvery(d, at, at.Add(time.Minute), 30*time.Second)
	}
	w.SharedFile(dailyAudit)
	w.TickEvery(d, to, to.Add(2*time.Minute), 30*time.Second)
}

func TestAJobAbsentAtItsTimeThenBackWithinCatchUpRunsAsCatchUp(t *testing.T) {
	w := New(t)
	w.SharedFile(dailyAudit)
	w.Register()

	absentBetween(w, At(19, 8, 50, 0), At(19, 9, 5, 0))

	runs := w.Runs()
	if len(runs) != 1 || runs[0].Status != "succeeded" || runs[0].Trigger != "catch_up" || !runs[0].ScheduledFor.Equal(At(19, 9, 0, 0)) {
		t.Fatalf("expected the 09:00 occurrence caught up, got %+v", runs)
	}
}

func TestAJobBackBeyondCatchUpHasItsOccurrenceMissed(t *testing.T) {
	w := New(t)
	w.SharedFile(dailyAudit)
	w.Register()

	absentBetween(w, At(19, 8, 50, 0), At(19, 22, 0, 0))

	if got := Statuses(w.Runs()); strings.Join(got, ",") != "missed" || w.Notes.Count("missed") != 1 {
		t.Fatalf("expected the 09:00 occurrence missed and notified, got %v, %d notification(s)", got, w.Notes.Count("missed"))
	}
}

func TestAJobBackAfterMoreThanAWeekIsANewJob(t *testing.T) {
	w := New(t)
	w.SharedFile(dailyAudit)
	w.Register()

	absentBetween(w, At(19, 8, 50, 0), At(26, 10, 0, 0))

	if runs := w.Runs(); len(runs) != 0 {
		t.Fatalf("expected nothing for the past, got %v", Statuses(runs))
	}
}

func TestAJobBackAfterMoreThanAWeekWithTheDaemonStoppedIsANewJob(t *testing.T) {
	w := New(t)
	w.SharedFile(dailyAudit)
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 8, 0, 0))
	os.Remove(filepath.Join(w.ProjectDir, ".ags.yml"))
	w.Tick(d, At(19, 8, 1, 0))
	d.Stop()

	w.SharedFile(dailyAudit)
	w.TickEvery(w.Daemon(), At(28, 10, 0, 0), At(28, 10, 3, 0), 30*time.Second)

	if runs := w.Runs(); len(runs) != 0 {
		t.Fatalf("expected nothing for the past, got %v", Statuses(runs))
	}
}

func TestAJobAbsentWhileItsFileIsInvalidForMoreThanAWeekKeepsItsCursor(t *testing.T) {
	w := New(t)
	w.SharedFile(dailyAudit)
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 9, 0, 0))
	os.Remove(filepath.Join(w.ProjectDir, ".ags.yml"))
	w.TickEvery(d, At(19, 9, 0, 30), At(19, 9, 1, 0), 30*time.Second)
	w.SharedFile("version: 1\njobs: [\n")
	w.TickEvery(d, At(19, 9, 1, 30), At(19, 9, 2, 0), 30*time.Second)
	w.Tick(d, At(28, 8, 0, 0))
	w.Tick(d, At(28, 8, 1, 0))

	w.SharedFile(dailyAudit)
	w.TickEvery(d, At(28, 10, 0, 0), At(28, 10, 3, 0), 30*time.Second)

	runs := w.Runs()
	if len(runs) != 2 || runs[0].Trigger != "catch_up" || runs[1].Status != "missed" {
		t.Fatalf("expected the past missed and the last occurrence caught up, got %+v", runs)
	}
}

func TestAJobDeletedThenRecreatedThroughAgsIsANewJob(t *testing.T) {
	for name, recreate := range map[string]func(w *World){
		"ags delete": func(w *World) {
			w.MustCLI("delete", "proj/audit", "--yes")
			w.SharedFile(dailyAudit)
		},
		"ags remove": func(w *World) {
			w.MustCLI("remove", "proj")
			w.Register()
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			w.SharedFile(dailyAudit)
			w.Register()
			d := w.Daemon()
			w.Tick(d, At(19, 8, 59, 0))
			recreate(w)
			w.TickEvery(d, At(19, 9, 5, 0), At(19, 9, 7, 0), 30*time.Second)
			if runs := w.Runs(); len(runs) != 0 {
				t.Fatalf("expected nothing for the past, got %v", Statuses(runs))
			}
		})
	}
}

func TestARegistryUnreadableForMoreThanAWeekLosesNoCursor(t *testing.T) {
	for name, broken := range map[string]string{"invalid": "projects: [\n", "emptied": ""} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			w.SharedFile(dailyAudit)
			w.Register()
			w.Tick(w.Daemon(), At(19, 9, 0, 0))
			registry, err := os.ReadFile(w.Paths.Registry())
			if err != nil {
				t.Fatal(err)
			}
			w.Write(w.Paths.Registry(), broken)
			restarted := w.Daemon()
			w.TickEvery(restarted, At(19, 9, 1, 0), At(28, 8, 0, 0), 12*time.Hour)
			w.TickEvery(restarted, At(28, 8, 1, 0), At(28, 8, 3, 0), 30*time.Second)
			if w.Notes.Count("invalid") != 1 {
				t.Fatalf("expected the registry reported once, got %d", w.Notes.Count("invalid"))
			}

			w.Write(w.Paths.Registry(), string(registry))
			w.TickEvery(restarted, At(28, 10, 0, 0), At(28, 10, 3, 0), 30*time.Second)

			runs := w.Runs()
			if len(runs) != 2 || runs[0].Trigger != "catch_up" || runs[1].Status != "missed" || runs[1].MissedCount != 8 {
				t.Fatalf("expected 8 missed occurrences and the last one caught up, got %+v", runs)
			}
		})
	}
}

func TestARegistryUnreadableAtStartThenRepairedLosesNoCursor(t *testing.T) {
	w := New(t)
	w.SharedFile(dailyAudit)
	w.Register()
	w.Tick(w.Daemon(), At(19, 8, 0, 0))
	registry, err := os.ReadFile(w.Paths.Registry())
	if err != nil {
		t.Fatal(err)
	}
	w.Write(w.Paths.Registry(), "projects: [\n")
	restarted := w.Daemon()
	w.TickEvery(restarted, At(19, 8, 58, 0), At(19, 9, 5, 0), 30*time.Second)

	w.Write(w.Paths.Registry(), string(registry))
	w.TickEvery(restarted, At(19, 9, 5, 30), At(19, 9, 7, 0), 30*time.Second)

	runs := w.Runs()
	if len(runs) != 1 || runs[0].Status != "succeeded" || runs[0].Trigger != "catch_up" {
		t.Fatalf("expected the 09:00 occurrence caught up, got %+v", runs)
	}
}
