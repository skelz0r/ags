package daemon_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
)

func enableHealth(w *World) {
	w.T.Helper()
	w.EnableNavette()
	machine, _ := os.ReadFile(w.Paths.MachineConfig())
	w.Write(w.Paths.MachineConfig(), strings.Replace(string(machine), "no_report]", "no_report, health]", 1))
}

func healthJob(schedule, command, precheck string) string {
	return `version: 1
timezone: Europe/Paris
jobs:
  watch:
    schedule: "` + schedule + `"
    command: ` + command + `
    precheck: '` + precheck + `'
    prompt: "Handle {precheck.output}."
`
}

type doctorCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Warn   bool   `json:"warn"`
	Detail string `json:"detail"`
}

func doctorChecks(w *World) map[string]doctorCheck {
	var checks []doctorCheck
	w.CLI("doctor", "--json").Decode(w.T, &checks)
	byName := map[string]doctorCheck{}
	for _, c := range checks {
		byName[c.Name] = c
	}
	return byName
}

func lastPost(t *testing.T, posts []NavettePost) NavettePost {
	t.Helper()
	if len(posts) == 0 {
		t.Fatalf("expected a post, got none")
	}
	return posts[len(posts)-1]
}

func TestAJobHandingOffEveryTwoHoursAndSkippingInBetweenRaisesNothing(t *testing.T) {
	w := New(t)
	enableHealth(w)
	w.SharedFile(healthJob("*/5 * * * *", "record", `case "$AGS_SCHEDULED_FOR" in *T?[02468]:00:00*) echo "item $AGS_SCHEDULED_FOR";; *) echo nothing new; exit 1;; esac`))
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 7, 59, 0))
	w.TickEvery(d, At(19, 8, 0, 0), At(20, 8, 0, 0), time.Minute)

	if got := len(w.Runs("--status", "succeeded")); got < 12 {
		t.Fatalf("expected a hand-off every two hours, got %d", got)
	}
	if posts := w.NavettePostsFor("ags:proj:watch"); len(posts) != 0 {
		t.Fatalf("a healthy watcher posts nothing, got %+v", posts)
	}
	for name, c := range doctorChecks(w) {
		if strings.HasSuffix(name, "proj/watch") {
			t.Fatalf("ags doctor has nothing to say about a healthy watcher, got %s: %+v", name, c)
		}
	}
}

func TestTheSameItemHandedOffFiveTimesInAWeekIsFlaggedAsALoop(t *testing.T) {
	w := New(t)
	enableHealth(w)
	w.SharedFile(healthJob("0 9 * * *", "agent", "echo issue-42"))
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 8, 59, 0))
	for day := 19; day <= 23; day++ {
		w.TickEvery(d, At(day, 9, 0, 0), At(day, 9, 1, 0), 30*time.Second)
		if day == 23 && len(w.NavettePostsFor("ags:proj:watch")) != 0 {
			t.Fatalf("4 hand-offs of the same item are not a loop yet, got %+v", w.NavettePostsFor("ags:proj:watch"))
		}
		run := w.Runs("--status", "succeeded")[0]
		w.Now = At(day, 9, 30, 0)
		w.MustCLI("report", run.ID, "--status", "done", "--summary", "Fixed.", "--ref", "https://errors.example.com/issues/42")
	}
	w.TickEvery(d, At(23, 10, 0, 0), At(23, 10, 1, 0), 30*time.Second)

	post := lastPost(t, w.NavettePostsFor("ags:proj:watch"))
	if post.Flags["--status"] != "waiting" || post.Flags["--title"] != "proj/watch : traite le même élément en boucle, à corriger ?" ||
		!strings.Contains(post.Flags["--description"], "https://errors.example.com/issues/42") {
		t.Fatalf("expected the loop to wait for the user, naming the item, got %+v", post)
	}
}

func TestABurstOfPrecheckErrorsStaysVisibleAfterTheNextSkip(t *testing.T) {
	w := New(t)
	enableHealth(w)
	w.SharedFile(healthJob("*/5 * * * *", "record", `test -e down && { echo "HTTP 502" >&2; exit 2; }; echo nothing new; exit 1`))
	w.Write("down", "")
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 7, 59, 0))
	w.TickEvery(d, At(19, 8, 0, 0), At(19, 8, 11, 0), time.Minute)
	os.Remove(filepath.Join(w.ProjectDir, "down"))
	w.TickEvery(d, At(19, 8, 12, 0), At(19, 8, 16, 0), time.Minute)

	post := lastPost(t, w.NavettePostsFor("ags:proj:watch"))
	if post.Flags["--status"] != "waiting" || post.Flags["--title"] != "proj/watch : vérification préalable instable, à fiabiliser ?" ||
		!strings.Contains(post.Flags["--description"], "3 erreurs de la vérification préalable (precheck) en 24 h") {
		t.Fatalf("expected the burst to stay in the inbox once the precheck skips again, got %+v", post)
	}
	if c, found := doctorChecks(w)["precheck_flaky proj/watch"]; !found || c.OK || c.Warn {
		t.Fatalf("expected ags doctor to fail on the burst, got %+v", c)
	}
}

func TestARunWithoutPrecheckAfterABurstOfErrorsIsNotARecovery(t *testing.T) {
	w := New(t)
	enableHealth(w)
	w.SharedFile(healthJob("*/5 * * * *", "record", `echo "HTTP 502" >&2; exit 2`))
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 7, 59, 0))
	w.TickEvery(d, At(19, 8, 0, 0), At(19, 8, 11, 0), time.Minute)
	w.Now = At(19, 8, 12, 0)
	w.MustCLI("run", "proj/watch", "--skip-precheck")

	checks := doctorChecks(w)
	if _, flaky := checks["precheck_flaky proj/watch"]; flaky {
		t.Fatalf("no precheck passed, the errors go on: not a burst behind a recovery, got %+v", checks)
	}
	if _, failing := checks["precheck proj/watch"]; !failing {
		t.Fatalf("expected the precheck still reported failing, got %+v", checks)
	}
}

func TestAPrecheckThatSkipsWithoutAReasonIsAWarningNotAFailure(t *testing.T) {
	w := New(t)
	enableHealth(w)
	w.SharedFile(healthJob("0 9 * * *", "record", "exit 1"))
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 8, 59, 0))
	w.TickEvery(d, At(19, 9, 0, 0), At(19, 9, 1, 0), 30*time.Second)

	if c := doctorChecks(w)["silent_skip proj/watch"]; !c.Warn {
		t.Fatalf("expected ags doctor to warn about a skip without reason, got %+v", c)
	}
	post := lastPost(t, w.NavettePostsFor("ags:proj:watch"))
	if post.Flags["--status"] != "waiting" || post.Flags["--title"] != "proj/watch : saute sans dire pourquoi, rien à faire ou plantage ?" {
		t.Fatalf("expected an item waiting for one of its options, not one shown as work in progress, got %+v", post)
	}
}

func TestAPrecheckThatSkipsWithWarningsIsReported(t *testing.T) {
	w := New(t)
	enableHealth(w)
	w.SharedFile(healthJob("0 9 * * *", "record", `echo "warning: time budget spent, 98 advisories left"; exit 1`))
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 8, 59, 0))
	w.TickEvery(d, At(19, 9, 0, 0), At(19, 9, 1, 0), 30*time.Second)

	post := lastPost(t, w.NavettePostsFor("ags:proj:watch"))
	if post.Flags["--title"] != "proj/watch : saute en signalant un problème, à corriger ?" || !strings.Contains(post.Flags["--description"], "time budget spent") {
		t.Fatalf("expected the warning in the inbox, got %+v", post)
	}
}

func TestAWeeklyRunCutShortDuringItsPrecheckIsAFailure(t *testing.T) {
	w := New(t)
	enableHealth(w)
	w.SharedFile(healthJob("0 9 * * 1", "record", "sleep 0.5; echo bump"))
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 8, 59, 30))
	w.Tick(d, At(19, 9, 0, 0))
	d.Stop()

	if got := Statuses(w.Runs()); strings.Join(got, ",") != "failed (interrupted)" {
		t.Fatalf("expected the run interrupted in its precheck, got %v", got)
	}
	w.Now = At(20, 11, 0, 0)
	if c, found := doctorChecks(w)["failed proj/watch"]; !found || c.OK || c.Warn {
		t.Fatalf("expected the interrupted weekly run to fail ags doctor once confirmed, got %+v", doctorChecks(w))
	}
	w.TickEvery(w.Daemon(), At(20, 11, 0, 0), At(20, 11, 1, 0), 30*time.Second)
	post := lastPost(t, w.NavettePostsFor("ags:proj:watch"))
	if !strings.Contains(post.Flags["--description"], "le daemon s'est arrêté pendant le run") {
		t.Fatalf("expected the item to blame the restart, not the command, got %q", post.Flags["--description"])
	}
}

func TestAnAdvisoryItemArchivedByTheUserDoesNotComeBackEveryHour(t *testing.T) {
	w := New(t)
	enableHealth(w)
	w.SharedFile(healthJob("0 * * * *", "record", `echo "warning: time budget spent, $$ advisories left"; exit 1`))
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 8, 59, 30), At(19, 12, 1, 0), 30*time.Second)

	onlyPost(t, w.NavettePostsFor("ags:proj:watch"), "waiting")
}

func TestAnAdvisoryItemPostedAsAnItemToReadIsPostedAgainOnceAsWaitingForItsOptions(t *testing.T) {
	w := New(t)
	enableHealth(w)
	w.SharedFile(healthJob("0 * * * *", "record", `echo "warning: time budget spent, 2 advisories left"; exit 1`))
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 8, 59, 30), At(19, 9, 1, 0), 30*time.Second)
	onlyPost(t, w.NavettePostsFor("ags:proj:watch"), "waiting")

	raw, err := os.ReadFile(w.Paths.StateFile())
	if err != nil {
		t.Fatal(err)
	}
	w.Write(w.Paths.StateFile(), strings.Replace(string(raw), `"status": "waiting",`, `"status": "unread",`, 1))
	w.TickEvery(d, At(19, 9, 1, 30), At(19, 11, 2, 0), 30*time.Second)

	onlyPost(t, w.NavettePostsFor("ags:proj:watch")[1:], "waiting")
}

func TestAnAdvisoryItemOffersTheDiagnosisOfTheJobAsItIsNowAfterAnEdit(t *testing.T) {
	w := New(t)
	enableHealth(w)
	job := healthJob("0 * * * *", "record", `echo "warning: time budget spent, $$ advisories left"; exit 1`)
	w.SharedFile(job)
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 8, 59, 30), At(19, 9, 1, 0), 30*time.Second)
	onlyPost(t, w.NavettePostsFor("ags:proj:watch"), "waiting")

	w.SharedFile(strings.Replace(job, "Handle {precheck.output}.", "Handle {precheck.output} carefully.", 1))
	w.MustCLI("approve", "proj/watch", "--yes")
	w.TickEvery(d, At(19, 9, 1, 30), At(19, 10, 2, 0), 30*time.Second)

	if res := w.CLI("action", "ags:proj:watch", "--label", "Diagnostiquer et corriger"); res.Exit != 0 {
		t.Fatalf("expected the button of the item to diagnose the edited job, got %+v", res)
	}
}
