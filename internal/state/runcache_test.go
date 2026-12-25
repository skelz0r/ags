package state_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/skelz0r/ags/internal/state"
)

func listedStatuses(t *testing.T, store *state.Store) map[string]string {
	t.Helper()
	runs, err := store.ListRuns(state.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	statuses := map[string]string{}
	for _, r := range runs {
		statuses[r.ID] = r.Status
	}
	return statuses
}

func ageRunsOf(t *testing.T, store *state.Store) {
	t.Helper()
	old := time.Now().Add(-time.Hour)
	err := filepath.WalkDir(store.Paths.RunsDir(), func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chtimes(path, old, old)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAnOpenTUISeesARunStartFinishAndDisappear(t *testing.T) {
	daemon := openStore(t)
	tui := &state.Store{Paths: daemon.Paths, Cache: state.NewRunCache()}
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	old := saveEntry(t, daemon, at, state.StatusSucceeded, "")
	ageRunsOf(t, daemon)
	if got := listedStatuses(t, tui); len(got) != 1 {
		t.Fatalf("expected the finished run alone, got %v", got)
	}

	run := saveEntry(t, daemon, at.Add(time.Hour), state.StatusRunning, "")
	if got := listedStatuses(t, tui); got[run.ID] != state.StatusRunning {
		t.Fatalf("expected the run that just started, got %v", got)
	}

	ageRunsOf(t, daemon)
	listedStatuses(t, tui)
	run.Status = state.StatusFailed
	if err := daemon.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	if got := listedStatuses(t, tui); got[run.ID] != state.StatusFailed {
		t.Fatalf("expected the run to be shown as failed once over, got %v", got)
	}

	if err := os.RemoveAll(daemon.RunDir(old)); err != nil {
		t.Fatal(err)
	}
	if got := listedStatuses(t, tui); len(got) != 1 || got[run.ID] == "" {
		t.Fatalf("expected the pruned run to disappear, got %v", got)
	}
}

func TestChangingAListedRunDoesNotChangeTheNextListing(t *testing.T) {
	store := openStore(t)
	store.Cache = state.NewRunCache()
	saveEntry(t, store, time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), state.StatusSucceeded, "")
	ageRunsOf(t, store)
	runs, err := store.ListRuns(state.Filter{})
	if err != nil {
		t.Fatal(err)
	}

	runs[0].Status = "changed by the caller"

	if got := listedStatuses(t, store)[runs[0].ID]; got != state.StatusSucceeded {
		t.Fatalf("expected the stored status, got %q", got)
	}
}

func TestARunReplacedByAnotherInTheSameInstantIsSeenByAnOpenTUI(t *testing.T) {
	daemon := openStore(t)
	tui := &state.Store{Paths: daemon.Paths, Cache: state.NewRunCache()}
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	first := saveEntry(t, daemon, at, state.StatusMissed, "")
	jobDir := filepath.Dir(daemon.RunDir(first))
	info, err := os.Stat(jobDir)
	if err != nil {
		t.Fatal(err)
	}
	listedStatuses(t, tui)

	if err := os.RemoveAll(daemon.RunDir(first)); err != nil {
		t.Fatal(err)
	}
	second := saveEntry(t, daemon, at.Add(time.Minute), state.StatusSkipped, state.ReasonUnapproved)
	if err := os.Chtimes(jobDir, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}

	if got := listedStatuses(t, tui); len(got) != 1 || got[second.ID] != state.StatusSkipped {
		t.Fatalf("expected only the new run, got %v", got)
	}
}
