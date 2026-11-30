package daemon_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
	"github.com/skelz0r/ags/internal/state"
)

const stagingPrecheck = `echo issue-42 > "$AGS_STAGED_STATE_DIR/seen"; echo issue-42`

func handedOff(w *World) int {
	return len(w.Runs("--status", "succeeded"))
}

func heldRuns(w *World) int {
	held := 0
	for _, r := range w.Runs() {
		if r.Status == "skipped" && r.Reason == "circuit open" {
			held += max(1, r.SkippedCount)
		}
	}
	return held
}

func runawayWorld(t *testing.T, job string) (*World, func(from, to time.Time)) {
	w := New(t)
	enableHealth(w)
	w.SharedFile(job)
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 7, 59, 0))
	return w, func(from, to time.Time) { w.TickEvery(d, from, to, time.Minute) }
}

func TestARunawayJobStopsHandingOffAtItsCeilingButKeepsRunningItsPrecheck(t *testing.T) {
	w, tick := runawayWorld(t, healthJob("*/5 * * * *", "record", stagingPrecheck))
	tick(At(19, 8, 0, 0), At(19, 9, 56, 0))

	if got := handedOff(w); got != 20 {
		t.Fatalf("expected 20 hand-offs, the default ceiling, got %d", got)
	}
	if got := heldRuns(w); got != 4 {
		t.Fatalf("expected the 4 occurrences past the ceiling held, got %d", got)
	}
	if _, err := os.Stat(filepath.Join(w.Paths.StateDir, "jobs", "proj", "watch", "seen")); err != nil {
		t.Fatalf("the state staged before the circuit opened is promoted: %v", err)
	}
	for _, r := range w.Runs() {
		if r.Reason == "circuit open" && !strings.Contains(fmt.Sprint(w.Show(r.ID)["precheck_log"]), "issue-42") {
			t.Fatalf("a held run still runs its precheck, which found the work, got %v", w.Show(r.ID))
		}
	}
	post := lastPost(t, w.NavettePostsFor("ags:proj:watch"))
	if post.Flags["--status"] != "waiting" || post.Flags["--title"] != "proj/watch : coupe-circuit ouvert" ||
		!strings.Contains(strings.Join(post.Args, " "), "--option Reprendre --option Relever le plafond") {
		t.Fatalf("expected the open circuit to wait for the user with its actions, got %+v", post)
	}
	if c, found := doctorChecks(w)["circuit_open proj/watch"]; !found || c.OK || c.Warn {
		t.Fatalf("expected ags doctor to fail on the open circuit, got %+v", doctorChecks(w))
	}
}

func TestAHeldRunLeavesWhatItsPrecheckFoundForTheResume(t *testing.T) {
	w, tick := runawayWorld(t, strings.Replace(healthJob("*/5 * * * *", "record", stagingPrecheck), "watch:", "watch:\n    max_handoffs_per_day: 1", 1))
	tick(At(19, 8, 0, 0), At(19, 8, 1, 0))
	os.Remove(filepath.Join(w.Paths.StateDir, "jobs", "proj", "watch", "seen"))
	tick(At(19, 8, 5, 0), At(19, 8, 6, 0))

	if got := heldRuns(w); got != 1 {
		t.Fatalf("expected the second occurrence held, got %d held", got)
	}
	if _, err := os.Stat(filepath.Join(w.Paths.StateDir, "jobs", "proj", "watch", "seen")); err == nil {
		t.Fatalf("a held run must not promote what its precheck staged: the work would be lost at the resume")
	}
}

func TestResumingClosesTheCircuitAndCountsHandOffsFromThere(t *testing.T) {
	w, tick := runawayWorld(t, healthJob("*/5 * * * *", "record", "echo issue-42"))
	tick(At(19, 8, 0, 0), At(19, 9, 56, 0))
	w.Now = At(19, 9, 57, 0)
	if out := w.MustCLI("resume", "proj/watch", "--").Stdout; !strings.Contains(out, "closed the circuit of proj/watch") {
		t.Fatalf("expected ags resume to close the circuit, got %q", out)
	}
	tick(At(19, 10, 0, 0), At(19, 10, 1, 0))

	if got := handedOff(w); got != 21 {
		t.Fatalf("expected the next occurrence handed off after the resume, got %d hand-offs", got)
	}
	if post := lastPost(t, w.NavettePostsFor("ags:proj:watch")); post.Flags["--status"] != "done" {
		t.Fatalf("expected the circuit item closed, got %+v", post)
	}
}

func TestRaisingTheCeilingFromTheInboxDoublesItAndHandsOffAgain(t *testing.T) {
	w, tick := runawayWorld(t, healthJob("*/5 * * * *", "record", "echo issue-42"))
	tick(At(19, 8, 0, 0), At(19, 9, 46, 0))
	w.Now = At(19, 9, 47, 0)
	out := w.MustCLI("action", "ags:proj:watch", "--label", "Relever le plafond").Stdout
	if !strings.Contains(out, "ceiling raised from 20 to 40") {
		t.Fatalf("expected the ceiling doubled, got %q", out)
	}
	tick(At(19, 9, 50, 0), At(19, 11, 36, 0))

	if got := handedOff(w); got != 40 {
		t.Fatalf("expected hand-offs to go on up to the raised ceiling of 40, got %d", got)
	}
}

func TestAJobCeilingSetInItsConfigWinsOverTheDefault(t *testing.T) {
	w, tick := runawayWorld(t, strings.Replace(healthJob("*/5 * * * *", "record", "echo issue-42"), "watch:", "watch:\n    max_handoffs_per_day: 3", 1))
	tick(At(19, 8, 0, 0), At(19, 8, 21, 0))

	if got, held := handedOff(w), heldRuns(w); got != 3 || held != 2 {
		t.Fatalf("expected 3 hand-offs then 2 held, got %d and %d", got, held)
	}
}

func TestAManualRunIsNeverHeld(t *testing.T) {
	w, tick := runawayWorld(t, strings.Replace(healthJob("*/5 * * * *", "record", "echo issue-42"), "watch:", "watch:\n    max_handoffs_per_day: 1", 1))
	tick(At(19, 8, 0, 0), At(19, 8, 6, 0))
	w.Now = At(19, 8, 7, 0)
	w.MustCLI("run", "proj/watch")

	if got := handedOff(w); got != 2 {
		t.Fatalf("expected the manual run handed off despite the open circuit, got %d hand-offs", got)
	}
}

func TestRaisingTheCeilingIsNotOfferedWhenTheJobSetsItsOwn(t *testing.T) {
	w, tick := runawayWorld(t, strings.Replace(healthJob("*/5 * * * *", "record", "echo issue-42"), "watch:", "watch:\n    max_handoffs_per_day: 3", 1))
	tick(At(19, 8, 0, 0), At(19, 8, 21, 0))

	post := lastPost(t, w.NavettePostsFor("ags:proj:watch"))
	if args := strings.Join(post.Args, " "); !strings.Contains(args, "--option Reprendre") || strings.Contains(args, "Relever le plafond") {
		t.Fatalf("the configured ceiling wins: only the resume is offered, got %+v", post)
	}
}

func TestAPrecheckThatPassesWhileTheCircuitIsOpenEndsAPrecheckFailure(t *testing.T) {
	w, tick := runawayWorld(t, strings.Replace(healthJob("*/5 * * * *", "record", `test -e down && { echo "HTTP 502" >&2; exit 2; }; echo issue-42`), "watch:", "watch:\n    max_handoffs_per_day: 1", 1))
	tick(At(19, 8, 0, 0), At(19, 8, 1, 0))
	w.Write("down", "")
	tick(At(19, 8, 5, 0), At(19, 8, 6, 0))
	os.Remove(filepath.Join(w.ProjectDir, "down"))
	tick(At(19, 8, 10, 0), At(19, 8, 11, 0))

	if _, failing := doctorChecks(w)["precheck proj/watch"]; failing {
		t.Fatalf("the held run's precheck passed: the precheck failure is over, got %+v", doctorChecks(w))
	}
}

func TestAnOpenCircuitReachesTheInboxEvenWithoutTheHealthEvent(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(strings.Replace(healthJob("*/5 * * * *", "record", "echo issue-42"), "watch:", "watch:\n    max_handoffs_per_day: 1", 1))
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 7, 59, 0))
	w.TickEvery(d, At(19, 8, 0, 0), At(19, 8, 6, 0), time.Minute)

	if post := lastPost(t, w.NavettePostsFor("ags:proj:watch")); post.Flags["--title"] != "proj/watch : coupe-circuit ouvert" {
		t.Fatalf("expected the open circuit in the inbox, got %+v", post)
	}
}

func TestTheCeilingFollowsTheJobsUsualPaceAboveTheFloor(t *testing.T) {
	w, tick := runawayWorld(t, healthJob("*/5 * * * *", "record", "echo issue-42"))
	store, err := state.Open(w.Paths)
	if err != nil {
		t.Fatal(err)
	}
	store.Update(func(st *state.State) error {
		days := map[string]int{}
		for back := 1; back <= 5; back++ {
			days[At(19, 12, 0, 0).AddDate(0, 0, -back).Format("2006-01-02")] = 10
		}
		st.Handoffs["proj/watch"] = &state.Handoffs{Days: days}
		return nil
	})
	tick(At(19, 8, 0, 0), At(19, 12, 16, 0))

	if got, held := handedOff(w), heldRuns(w); got != 50 || held != 2 {
		t.Fatalf("a job handing off 10 times a day gets a ceiling of 50, got %d hand-offs and %d held", got, held)
	}
}
