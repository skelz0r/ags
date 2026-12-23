package daemon_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
	"github.com/skelz0r/ags/internal/daemon"
)

const brokenPrecheck = `version: 1
timezone: Europe/Paris
jobs:
  check:
    schedule: "* * * * *"
    precheck: "test -e fixed || { echo token=hunter2 >&2; exit 2; }"
    prompt: Check.
`

func onlyPost(t *testing.T, posts []NavettePost, status string) NavettePost {
	t.Helper()
	if len(posts) != 1 {
		t.Fatalf("expected one post, got %d: %+v", len(posts), posts)
	}
	if posts[0].Flags["--status"] != status {
		t.Fatalf("expected status %s, got %+v", status, posts[0].Flags)
	}
	return posts[0]
}

func TestAPrecheckFailingRepeatedlyIsOneInboxItemClosedOnceItPasses(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(brokenPrecheck)
	w.Register()
	t.Setenv("HERDR_PANE_ID", "w1:p1")
	t.Setenv("CLAUDE_CODE_BRIDGE_SESSION_ID", "session-of-the-shell")
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 3, 0), 30*time.Second)

	if w.Notes.Count("precheck_error") != 4 {
		t.Fatalf("desktop keeps notifying each precheck error, got %d", w.Notes.Count("precheck_error"))
	}
	post := onlyPost(t, w.NavettePostsFor("ags:proj:check"), "waiting")
	if post.Flags["--type"] != "ags" || post.Flags["--title"] != "proj/check: precheck fails" {
		t.Fatalf("expected an ags item titled after the job, got %+v", post.Flags)
	}
	desc := post.Flags["--description"]
	for _, want := range []string{
		"Le precheck a échoué le Mon 19 Oct 10:00 : le job n'a pas tourné.",
		"**Ce qui a planté** : le precheck `test -e fixed || { echo token=hunter2 >&2; exit 2; }` (exit 2). Dernière ligne de sa sortie : `token=hunter2`",
		"**À faire** : corrige le precheck ou ce qu'il interroge",
		"Fin de la sortie du precheck :\n\n```\ntoken=hunter2\n```",
		"Cet item se ferme tout seul au prochain precheck qui passe.",
	} {
		if !strings.Contains(desc, want) {
			t.Fatalf("the item shows what failed without opening the Mac, expected %q in %q", want, desc)
		}
	}
	if options := optionsOf(post); !slices.Equal(options, []string{"Relancer", "Diagnostiquer"}) || slices.Contains(post.Args, "--notify") {
		t.Fatalf("expected the item to offer a rerun and a diagnosis, got %v", post.Args)
	}
	if post.Bridge != "unset" || post.Pane != "unset" {
		t.Fatalf("the item must not be tied to the pane the daemon was started from, got bridge %q pane %q", post.Bridge, post.Pane)
	}
	if resolved, _ := filepath.EvalSymlinks(w.ProjectDir); post.Cwd != resolved && post.Cwd != w.ProjectDir {
		t.Fatalf("navette runs from the project so the item gets its tag, got %q", post.Cwd)
	}

	w.Write("fixed", "")
	w.TickEvery(d, At(19, 10, 3, 30), At(19, 10, 4, 30), 30*time.Second)
	posts := w.NavettePostsFor("ags:proj:check")
	if len(posts) != 2 || posts[1].Flags["--status"] != "done" || posts[1].Flags["--description"] != "Le precheck passe de nouveau." {
		t.Fatalf("expected the item closed once the precheck passes, got %+v", posts)
	}
	w.TickEvery(d, At(19, 10, 5, 0), At(19, 10, 5, 30), 30*time.Second)
	if len(w.NavettePosts()) != 2 {
		t.Fatalf("nothing more to post once resolved, got %+v", w.NavettePosts())
	}
}

func TestAJobWaitingForApprovalIsAnInboxItemClosedByTheApproval(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(checkJob("* * * * *", "Check.", "true"))
	w.MustCLI("add", w.ProjectDir, "--name", "proj")
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 2, 0), 30*time.Second)

	post := onlyPost(t, w.NavettePostsFor("ags:proj:check@approval"), "waiting")
	if !strings.Contains(post.Flags["--description"], "`ags approve proj/check`") {
		t.Fatalf("expected the item to say how to approve, got %q", post.Flags["--description"])
	}
	if desc := post.Flags["--description"]; !strings.Contains(desc, "```diff\n@@ -1,0 +1,") || !strings.Contains(desc, "\n+   Check.\n") {
		t.Fatalf("a job never approved shows all it would run as added lines, got %q", desc)
	}

	w.MustCLI("approve", "proj/check", "--yes")
	w.TickEvery(d, At(19, 10, 2, 30), At(19, 10, 3, 0), 30*time.Second)
	posts := w.NavettePostsFor("ags:proj:check@approval")
	if len(posts) != 2 || posts[1].Flags["--status"] != "done" || posts[1].Flags["--description"] != "Approved." {
		t.Fatalf("expected the approval to close the item, got %+v", posts)
	}

	w.SharedFile(checkJob("* * * * *", "Check twice.", "true"))
	w.TickEvery(d, At(19, 10, 3, 30), At(19, 10, 4, 0), 30*time.Second)
	changed := onlyPost(t, w.NavettePostsFor("ags:proj:check@approval")[2:], "waiting")
	desc := changed.Flags["--description"]
	if !strings.Contains(desc, "\n-   Check.\n+   Check twice.\n") || strings.Contains(desc, "Never approved") {
		t.Fatalf("a changed job shows what changed since the approval, got %q", desc)
	}
	if strings.Contains(desc, "  command: ") {
		t.Fatalf("lines far from the change stay out of the item, got %q", desc)
	}
}

func TestAHandOffWithoutReportWaitsInTheInboxUntilTheAgentReports(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(strings.Replace(cveWatch, `"0 9 * * *"`, `"0 9 19 10 *"`, 1))
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 8, 59, 40))
	w.Tick(d, At(19, 9, 0, 10))
	d.Wait()
	w.TickEvery(d, At(20, 8, 59, 0), At(20, 9, 0, 0), 30*time.Second)
	if posts := w.NavettePosts(); len(posts) != 0 {
		t.Fatalf("a hand-off within report_within is not a problem, got %+v", posts)
	}

	w.TickEvery(d, At(20, 9, 1, 0), At(20, 9, 1, 30), 30*time.Second)
	post := onlyPost(t, w.NavettePostsFor("ags:proj:cve-watch"), "waiting")
	if !strings.Contains(post.Flags["--description"], "no `ags report` within 1d") {
		t.Fatalf("expected the item to name the missing report, got %q", post.Flags["--description"])
	}

	w.MustCLI("report", w.Runs()[0].ID, "--status", "done", "--summary", "Patched.")
	w.TickEvery(d, At(20, 9, 2, 0), At(20, 9, 2, 0), 30*time.Second)
	posts := w.NavettePostsFor("ags:proj:cve-watch")
	if len(posts) != 2 || posts[1].Flags["--status"] != "done" {
		t.Fatalf("expected the report to close the item, got %+v", posts)
	}
}

func TestAnInvalidProjectFileIsAnInboxItemUntilFixed(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(checkJob("0 9 * * *", "Check.", "true"))
	w.Register()
	d := w.Daemon()
	w.SharedFile("version: 1\njobs: [oops\n")
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 1, 0), 30*time.Second)

	post := onlyPost(t, w.NavettePostsFor("ags:proj:@config"), "waiting")
	if post.Flags["--title"] != "ags: invalid config for proj" {
		t.Fatalf("expected the item to name the project, got %+v", post.Flags)
	}

	w.SharedFile(checkJob("0 9 * * *", "Check.", "true"))
	w.TickEvery(d, At(19, 10, 1, 30), At(19, 10, 1, 30), 30*time.Second)
	posts := w.NavettePostsFor("ags:proj:@config")
	if len(posts) != 2 || posts[1].Flags["--status"] != "done" || posts[1].Flags["--description"] != "Config fixed." {
		t.Fatalf("expected the fix to close the item, got %+v", posts)
	}
}

func TestAnUnreachableNavetteNeverStopsTheDaemonAndIsRetriedLater(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(brokenPrecheck)
	w.Register()
	w.NavetteDown(true)
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 2, 0), 30*time.Second)

	if got := Statuses(w.Runs()); len(got) != 3 || got[2] != "precheck_error (precheck exit 2)" {
		t.Fatalf("expected the job to keep running, got %v", got)
	}
	if w.Notes.Count("precheck_error") != 3 {
		t.Fatalf("desktop still notifies, got %d", w.Notes.Count("precheck_error"))
	}
	if attempts := len(w.NavettePosts()); attempts != 1 {
		t.Fatalf("expected one attempt, then a pause before retrying, got %d", attempts)
	}
	log, _ := os.ReadFile(w.Paths.DaemonLog())
	if strings.Count(string(log), "not posted") != 1 || !strings.Contains(string(log), "serveur navette indisponible") {
		t.Fatalf("expected the failure logged once, got:\n%s", log)
	}

	w.NavetteDown(false)
	w.TickEvery(d, At(19, 10, 6, 0), At(19, 10, 8, 0), 30*time.Second)
	posts := w.NavettePostsFor("ags:proj:check")
	if len(posts) == 0 || posts[len(posts)-1].Flags["--status"] != "waiting" {
		t.Fatalf("expected the item posted once navette is back, got %+v", posts)
	}
}

func TestADailyHandOffWithoutReportStaysInTheInboxPastTheNextOccurrence(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(cveWatch)
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 8, 59, 30), At(19, 9, 0, 0), 30*time.Second)
	w.TickEvery(d, At(20, 8, 59, 0), At(20, 9, 2, 0), 30*time.Second)

	posts := w.NavettePostsFor("ags:proj:cve-watch")
	if len(posts) != 1 || posts[0].Flags["--status"] != "waiting" || !strings.Contains(posts[0].Flags["--description"], "Mon 19 Oct 09:00") {
		t.Fatalf("expected the first day's missing report to stay open after the second run, got %+v", posts)
	}
}

func TestAStreakLongerThanTheLookBackIsStillOnePost(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(brokenPrecheck)
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 35, 0), 30*time.Second)
	onlyPost(t, w.NavettePostsFor("ags:proj:check"), "waiting")

	w.TickEvery(d, At(19, 10, 35, 30), At(19, 11, 1, 0), 30*time.Second)
	posts := w.NavettePostsFor("ags:proj:check")
	if len(posts) != 2 || !strings.Contains(posts[1].Flags["--description"], "depuis Mon 19 Oct 10:00 (plus de 30 runs de suite)") {
		t.Fatalf("expected one hourly repost keeping the streak's first failure, got %+v", posts)
	}
}

func TestAFailingWeeklyJobStaysOpenPastSevenDays(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(strings.Replace(brokenPrecheck, `"* * * * *"`, `"0 10 1 * *"`, 1))
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(1, 9, 59, 30), At(1, 10, 0, 30), 30*time.Second)
	onlyPost(t, w.NavettePostsFor("ags:proj:check"), "waiting")

	w.TickEvery(d, At(10, 10, 0, 0), At(10, 10, 1, 30), 30*time.Second)
	onlyPost(t, w.NavettePostsFor("ags:proj:check"), "waiting")
}

func TestAMissingNavetteBinaryNeverStopsTheDaemon(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.Env["PATH"] = "/usr/bin:/bin"
	w.SharedFile(brokenPrecheck)
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 1, 0), 30*time.Second)

	if got := w.Runs(); len(got) != 2 || w.Notes.Count("precheck_error") != 2 {
		t.Fatalf("expected the job to keep running and notifying on desktop, got %v", Statuses(got))
	}
	if log, _ := os.ReadFile(w.Paths.DaemonLog()); !strings.Contains(string(log), "navette not found in PATH") {
		t.Fatalf("expected the missing binary logged, got:\n%s", log)
	}
}

func TestABrokenRegistryDoesNotCloseAProjectConfigItem(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(checkJob("0 9 * * *", "Check.", "true"))
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 0), At(19, 9, 59, 0), 30*time.Second)
	w.SharedFile("version: 1\njobs: [oops\n")
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)
	onlyPost(t, w.NavettePostsFor("ags:proj:@config"), "waiting")

	w.Write(w.Paths.Registry(), "projects: [oops\n")
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 1, 0), 30*time.Second)
	onlyPost(t, w.NavettePostsFor("ags:registry:@config"), "waiting")
	onlyPost(t, w.NavettePostsFor("ags:proj:@config"), "waiting")
}

func TestANewStreakAfterAnUnpostedRecoveryIsPostedWithItsOwnStart(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(brokenPrecheck)
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 30), 30*time.Second)
	onlyPost(t, w.NavettePostsFor("ags:proj:check"), "waiting")

	w.NavetteDown(true)
	w.Write("fixed", "")
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 1, 30), 30*time.Second)
	os.Remove(filepath.Join(w.ProjectDir, "fixed"))
	w.TickEvery(d, At(19, 10, 2, 0), At(19, 10, 5, 30), 30*time.Second)
	w.NavetteDown(false)
	w.TickEvery(d, At(19, 10, 6, 0), At(19, 10, 7, 0), 30*time.Second)

	posts := w.NavettePostsFor("ags:proj:check")
	last := posts[len(posts)-1]
	if len(posts) != 2 || last.Flags["--status"] != "waiting" || !strings.Contains(last.Flags["--description"], "depuis Mon 19 Oct 10:02") {
		t.Fatalf("expected the new streak posted with its own start, got %+v", posts)
	}
}

func TestOccurrencesMissedDuringALongAbsenceOpenAnItem(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(`version: 1
timezone: Europe/Paris
jobs:
  daily:
    schedule: "0 9 * * *"
    prompt: Daily.
    catch_up: never
`)
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(1, 8, 59, 30), At(1, 9, 0, 0), 30*time.Second)
	w.TickEvery(d, At(10, 9, 30, 0), At(10, 9, 31, 30), 30*time.Second)

	post := onlyPost(t, w.NavettePostsFor("ags:proj:daily"), "unread")
	if !strings.Contains(post.Flags["--description"], "the last at Sat 10 Oct 09:00") {
		t.Fatalf("expected the missed occurrences up to today, got %q", post.Flags["--description"])
	}
}

func TestAMissingReportStaysOpenWhileLaterRunsReport(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	machine, _ := os.ReadFile(w.Paths.MachineConfig())
	w.Write(w.Paths.MachineConfig(), strings.Replace(string(machine),
		"  agent:\n    argv: [\"sh\", \"-c\", \"cat > /dev/null; echo handed-off\"]\n    timeout: 10s\n",
		"  agent:\n    argv: [\"sh\", \"-c\", \"cat > /dev/null; echo handed-off\"]\n    timeout: 10s\n    report_within: 2m\n", 1))
	w.SharedFile(`version: 1
timezone: Europe/Paris
jobs:
  handoff:
    schedule: "* * * * *"
    command: agent
    prompt: Hand off.
`)
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 30), 30*time.Second)
	forgotten := w.Runs()[0].ID
	for at := At(19, 10, 1, 0); at.Before(At(19, 10, 40, 0)); at = at.Add(time.Minute) {
		w.TickEvery(d, at, at.Add(30*time.Second), 30*time.Second)
		if latest := w.Runs()[0]; latest.ID != forgotten && latest.Status == "succeeded" {
			w.CLI("report", latest.ID, "--status", "done", "--summary", "Done.")
		}
	}

	posts := w.NavettePostsFor("ags:proj:handoff")
	if len(posts) == 0 || posts[len(posts)-1].Flags["--status"] != "waiting" {
		t.Fatalf("expected the forgotten report to keep the item open, got %+v", posts)
	}
}

func TestTheForgottenReportKeepsTheItemWhenALaterRunMissesItsReportToo(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	machine, _ := os.ReadFile(w.Paths.MachineConfig())
	w.Write(w.Paths.MachineConfig(), strings.Replace(string(machine),
		"  agent:\n    argv: [\"sh\", \"-c\", \"cat > /dev/null; echo handed-off\"]\n    timeout: 10s\n",
		"  agent:\n    argv: [\"sh\", \"-c\", \"cat > /dev/null; echo handed-off\"]\n    timeout: 10s\n    report_within: 2m\n", 1))
	w.SharedFile(`version: 1
timezone: Europe/Paris
jobs:
  handoff:
    schedule: "* * * * *"
    command: agent
    prompt: Hand off.
`)
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 30), 30*time.Second)
	forgotten := w.Runs()[0].ID
	for at := At(19, 10, 1, 0); at.Before(At(19, 10, 40, 0)); at = at.Add(time.Minute) {
		w.TickEvery(d, at, at.Add(30*time.Second), 30*time.Second)
		if latest := w.Runs()[0]; latest.ID != forgotten && latest.Status == "succeeded" && at.Before(At(19, 10, 35, 0)) {
			w.CLI("report", latest.ID, "--status", "done", "--summary", "Done.")
		}
	}
	for _, r := range w.Runs() {
		if r.ID != forgotten && r.Status == "succeeded" {
			w.CLI("report", r.ID, "--status", "done", "--summary", "Done.")
		}
	}
	w.TickEvery(d, At(19, 10, 40, 0), At(19, 10, 40, 30), 30*time.Second)

	posts := w.NavettePostsFor("ags:proj:handoff")
	if last := posts[len(posts)-1]; last.Flags["--status"] != "waiting" || !strings.Contains(last.Flags["--description"], forgotten) {
		t.Fatalf("expected the item to stay on the forgotten run once the later ones report, got %+v", posts)
	}
}

func failTwice(w *World, d *daemon.Daemon) {
	w.Write(filepath.Join(w.ProjectDir, "fail"), "")
	w.TickEvery(d, At(19, 8, 59, 30), At(19, 9, 0, 30), 30*time.Second)
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 1, 0), 30*time.Second)
}

func TestAnIsolatedFailureFollowedByAPrecheckWithNothingToDoNeverReachesTheInbox(t *testing.T) {
	w := alertWorld(t)
	w.EnableNavette()
	w.Register()
	d := w.Daemon()
	w.Write(filepath.Join(w.ProjectDir, "fail"), "")
	w.TickEvery(d, At(19, 8, 59, 30), At(19, 9, 0, 30), 30*time.Second)
	w.Write(filepath.Join(w.ProjectDir, "alerts"), "")
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 13, 0, 30), 30*time.Second)
	w.TickEvery(d, At(21, 9, 0, 0), At(21, 9, 0, 30), 30*time.Second)

	if posts := w.NavettePostsFor("ags:proj:watch"); len(posts) != 0 {
		t.Fatalf("one failure then prechecks with nothing to do: the job is back to normal, nothing to post, got %+v", posts)
	}
}

func TestAJobFailingSeveralTimesInARowReachesTheInboxWithTheRealErrorAndWhatToDo(t *testing.T) {
	w := alertWorld(t)
	w.EnableNavette()
	w.Register()
	d := w.Daemon()
	w.Write(filepath.Join(w.ProjectDir, "fail"), "")
	w.TickEvery(d, At(19, 8, 59, 30), At(19, 9, 0, 30), 30*time.Second)
	if posts := w.NavettePostsFor("ags:proj:watch"); len(posts) != 0 {
		t.Fatalf("a single failure waits for the next run before reaching the inbox, got %+v", posts)
	}
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 1, 0), 30*time.Second)

	post := onlyPost(t, w.NavettePostsFor("ags:proj:watch"), "waiting")
	desc := post.Flags["--description"]
	for _, want := range []string{
		"Le job a échoué 2 fois de suite depuis Mon 19 Oct 09:00.",
		"**Ce qui a planté** : la commande `dispatch` s'est arrêtée au bout de 0 s (exit 1) sans lancer l'agent. Erreur : `unreadable tab 1 of herdr workspace wW`",
		"**À faire** : l'agent n'a jamais démarré, relancer ne suffira pas : corrige la commande `dispatch` ou le script qu'elle appelle, puis relance avec `ags run proj/watch` pour vérifier.",
		"Le precheck avait trouvé du travail : son état n'a pas été validé, le prochain run le retrouvera.",
		"Fin du stderr :\n\n```\ndispatch: enqueue\nunreadable tab 1 of herdr workspace wW\n```",
		"Cet item se ferme tout seul dès qu'un run réussit ou qu'un precheck passe sans rien à faire.",
	} {
		if !strings.Contains(desc, want) {
			t.Fatalf("expected the description to contain %q, got %q", want, desc)
		}
	}
	if post.Flags["--title"] != "proj/watch en échec" {
		t.Fatalf("expected the item titled after the job, got %q", post.Flags["--title"])
	}
	if options := optionsOf(post); !slices.Equal(options, []string{"Relancer", "Diagnostiquer"}) || !strings.Contains(desc, "« Diagnostiquer »") {
		t.Fatalf("a failing job offers the same rerun and diagnosis as a failing precheck, got %v", post.Args)
	}
}

func TestAFailureItemClosesOnceAPrecheckFindsNothingToDo(t *testing.T) {
	w := alertWorld(t)
	w.EnableNavette()
	w.Register()
	d := w.Daemon()
	failTwice(w, d)
	w.Write(filepath.Join(w.ProjectDir, "alerts"), "")
	w.TickEvery(d, At(19, 10, 59, 30), At(19, 13, 0, 30), 30*time.Second)

	posts := w.NavettePostsFor("ags:proj:watch")
	last := posts[len(posts)-1]
	if len(posts) != 2 || last.Flags["--status"] != "done" ||
		last.Flags["--description"] != "Le job est revenu à la normale : le precheck du Mon 19 Oct 11:00 est passé sans rien à faire." {
		t.Fatalf("expected the item closed once the precheck has nothing to do, got %+v", posts)
	}
}

func TestARareJobFailingOnceReachesTheInboxWhenNoRunGoesThroughWithinADay(t *testing.T) {
	w := alertWorld(t)
	w.SharedFile(strings.Replace(alertWatch, "0 * * * *", "0 9 * * 1", 1))
	w.EnableNavette()
	w.Register()
	d := w.Daemon()
	w.Write(filepath.Join(w.ProjectDir, "fail"), "")
	w.TickEvery(d, At(19, 8, 59, 30), At(19, 9, 0, 30), 30*time.Second)
	w.TickEvery(d, At(20, 10, 0, 0), At(20, 10, 3, 0), 30*time.Second)
	if posts := w.NavettePostsFor("ags:proj:watch"); len(posts) != 0 {
		t.Fatalf("a weekly job failing once is not reported within the first day, got %+v", posts)
	}
	w.TickEvery(d, At(20, 11, 1, 0), At(20, 11, 3, 0), 30*time.Second)

	post := onlyPost(t, w.NavettePostsFor("ags:proj:watch"), "waiting")
	if !strings.Contains(post.Flags["--description"], "Le job a échoué le Mon 19 Oct 09:00 et aucun run n'est passé depuis.") {
		t.Fatalf("expected the isolated failure reported past 26 hours, got %q", post.Flags["--description"])
	}
}

func TestAFrenchInboxItemReachesNavetteUnderAUTF8LocaleWhenTheDaemonHasNone(t *testing.T) {
	t.Setenv("LC_ALL", "")
	t.Setenv("LC_CTYPE", "")
	t.Setenv("LANG", "")
	w := alertWorld(t)
	w.EnableNavette()
	w.Register()
	d := w.Daemon()
	failTwice(w, d)

	post := onlyPost(t, w.NavettePostsFor("ags:proj:watch"), "waiting")
	if !strings.Contains(strings.ToUpper(post.Locale), "UTF-8") {
		t.Fatalf("launchd starts the daemon without a locale and navette then rejects accented text, expected a UTF-8 locale, got %q", post.Locale)
	}
}

func optionsOf(post NavettePost) []string {
	var options []string
	for i, arg := range post.Args {
		if arg == "--option" && i+1 < len(post.Args) {
			options = append(options, post.Args[i+1])
		}
	}
	return options
}

func pinnedFingerprint(t *testing.T, post NavettePost) string {
	t.Helper()
	label := optionsOf(post)[0]
	start := strings.Index(label, "(")
	if !strings.HasPrefix(label, "Approuver ce diff (") || !strings.HasSuffix(label, ")") {
		t.Fatalf("expected the approval option to name its fingerprint, got %q", label)
	}
	return label[start+1 : len(label)-1]
}

func TestAJobWaitingForApprovalCanBeApprovedOrIteratedFromTheInboxInASessionOfItsProject(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(checkJob("* * * * *", "Check.", "true"))
	w.MustCLI("add", w.ProjectDir, "--name", "proj")
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)

	post := onlyPost(t, w.NavettePostsFor("ags:proj:check@approval"), "waiting")
	resolved, _ := filepath.EvalSymlinks(w.ProjectDir)
	if target := post.Flags["--target"]; target != "dispatch:"+w.ProjectDir && target != "dispatch:"+resolved {
		t.Fatalf("a click must start a session in the project of the job, got target %q", target)
	}
	fingerprint := pinnedFingerprint(t, post)
	options := optionsOf(post)
	if len(options) != 2 || len(fingerprint) != 32 || options[1] != "Itérer" {
		t.Fatalf("expected to approve exactly the version shown, or iterate on it, got %v", options)
	}
	if post.Bridge != "unset" || post.Pane != "unset" {
		t.Fatalf("the item must not be tied to the pane the daemon was started from, got bridge %q pane %q", post.Bridge, post.Pane)
	}

	w.Env["NAVETTE_DISPATCHED"] = "dispatch:" + w.ProjectDir
	for _, args := range [][]string{{"--label", options[1]}, {"--free-text"}} {
		res := w.MustCLI(append([]string{"action", "ags:proj:check@approval"}, args...)...)
		if !strings.Contains(res.Stdout, "Iterate on proj/check") || !strings.Contains(w.CLI("approve", "proj", "--json").Stdout, `"proj/check"`) {
			t.Fatalf("iterating hands the session a brief and approves nothing, got %s", res.Stdout)
		}
	}

	for _, label := range []string{"--json", "--", "", "--free-text", "-free-text", "--free-text=true"} {
		if res := w.CLI("action", "ags:proj:check@approval", "--label", label); res.Exit == 0 {
			t.Fatalf("a label the command line would swallow is none ags offered and must run nothing, %q got %s", label, res.Stdout)
		}
	}

	w.SharedFile(checkJob("* * * * *", "Check twice.", "true"))
	for _, label := range options {
		if res := w.CLI("action", "ags:proj:check@approval", "--label", label); res.Exit == 0 || !strings.Contains(res.Stderr+res.Stdout, "nothing run") {
			t.Fatalf("a click on an item whose job changed since must run nothing and say so, %q got %s", label, res.Stdout)
		}
	}
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 1, 0), 30*time.Second)
	changed := onlyPost(t, w.NavettePostsFor("ags:proj:check@approval")[1:], "waiting")
	newer := pinnedFingerprint(t, changed)
	if newer == fingerprint {
		t.Fatalf("the newer version asks again for its own approval, got %v", optionsOf(changed))
	}
	if res := w.CLI("action", "ags:proj:check@approval", "--label", options[0]); res.Exit == 0 {
		t.Fatalf("a stale approval label must approve nothing, got %s", res.Stdout)
	}
	if res := w.CLI("action", "ags:proj:check@approval", "--label", "Approuver ce diff ("+newer[:6]+")"); res.Exit == 0 {
		t.Fatalf("a label ags did not post must run nothing, got %s", res.Stdout)
	}

	w.MustCLI("action", "ags:proj:check@approval", "--label", optionsOf(changed)[0])
	w.TickEvery(d, At(19, 10, 1, 30), At(19, 10, 2, 0), 30*time.Second)
	if posts := w.NavettePostsFor("ags:proj:check@approval"); posts[len(posts)-1].Flags["--status"] != "done" {
		t.Fatalf("the approval of the version shown closes the item, got %+v", posts[len(posts)-1].Flags)
	}
	if res := w.CLI("action", "ags:proj:check@approval", "--label", optionsOf(changed)[0]); res.Exit == 0 {
		t.Fatalf("a resolved item offers nothing any more, got %s", res.Stdout)
	}
}

func TestASessionStartedFromTheInboxApprovesOnlyThroughThePinnedFingerprint(t *testing.T) {
	w := New(t)
	w.SharedFile(checkJob("* * * * *", "Check.", "true"))
	w.MustCLI("add", w.ProjectDir, "--name", "proj")
	var pending struct {
		Pending []struct {
			Fingerprint string `json:"fingerprint"`
		} `json:"pending"`
	}
	w.CLI("approve", "proj", "--json").Decode(t, &pending)
	fingerprint := pending.Pending[0].Fingerprint

	w.Env["NAVETTE_DISPATCHED"] = "dispatch:" + w.ProjectDir
	if res := w.CLI("approve", "proj/check", "--yes"); res.Exit == 0 {
		t.Fatalf("a session started from the inbox must not approve without the fingerprint of its click, got %s", res.Stdout)
	}
	if res := w.CLI("approve", "proj/check", "--yes", "--fingerprints", fingerprint[:31]); res.Exit == 0 || !strings.Contains(res.Stderr, "at least 32 characters") {
		t.Fatalf("a prefix shorter than the one the item shows pins nothing and must be refused, got %s", res.Stdout)
	}
	w.MustCLI("approve", "proj/check", "--yes", "--fingerprints", fingerprint[:32])
}

func TestAnApprovalWithATruncatedDiffIsOnlyOfferedToIterate(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(checkJob("* * * * *", strings.Repeat("Check every line again. ", 1200), "true"))
	w.MustCLI("add", w.ProjectDir, "--name", "proj")
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)

	post := onlyPost(t, w.NavettePostsFor("ags:proj:check@approval"), "waiting")
	if options := optionsOf(post); len(options) != 1 || options[0] != "Itérer" {
		t.Fatalf("a diff cut short cannot be approved from the inbox, got %v", options)
	}
	var pending struct {
		Pending []struct {
			Fingerprint string `json:"fingerprint"`
		} `json:"pending"`
	}
	w.CLI("approve", "proj", "--json").Decode(t, &pending)
	forged := "Approuver ce diff (" + pending.Pending[0].Fingerprint[:32] + ")"
	if res := w.CLI("action", "ags:proj:check@approval", "--label", forged); res.Exit == 0 || !strings.Contains(res.Stderr+res.Stdout, "nothing run") {
		t.Fatalf("a well-formed approval label ags never offered must approve nothing, got %s", res.Stdout)
	}
}

func TestAnApprovalItemStillReachesANavetteClientWithoutTargets(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.NavetteWithoutTargets(true)
	w.SharedFile(checkJob("* * * * *", "Check.", "true"))
	w.MustCLI("add", w.ProjectDir, "--name", "proj")
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)

	refused := w.NavettePosts()[0]
	if !refused.Failed || refused.Flags["--target"] == "" {
		t.Fatalf("expected a first post with its actions, refused by the older navette, got %+v", refused)
	}
	post := onlyPost(t, w.NavettePostsFor("ags:proj:check@approval"), "waiting")
	if post.Flags["--target"] != "" || len(optionsOf(post)) != 0 {
		t.Fatalf("an older navette refusing --target still gets the item, without actions, got %v", post.Args)
	}

	w.NavetteWithoutTargets(false)
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 30, 0), 30*time.Second)
	if posts := w.NavettePostsFor("ags:proj:check@approval"); len(posts) != 1 {
		t.Fatalf("the item is not reposted at every tick meanwhile, got %d posts", len(posts))
	}
	w.TickEvery(d, At(19, 10, 30, 30), At(19, 11, 1, 0), 30*time.Second)
	upgraded := onlyPost(t, w.NavettePostsFor("ags:proj:check@approval")[1:], "waiting")
	if len(optionsOf(upgraded)) != 2 {
		t.Fatalf("once navette takes --target, the item gets its actions within the hour, got %v", upgraded.Args)
	}
}

func TestAProjectTooDeepForADispatchedSessionStillGetsItsApprovalItem(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	deep := filepath.Join(w.Root, strings.Repeat("d", 100), strings.Repeat("e", 100))
	w.Write(filepath.Join(deep, ".ags.yml"), checkJob("* * * * *", "Check.", "true"))
	w.MustCLI("add", deep, "--name", "proj")
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)

	post := onlyPost(t, w.NavettePostsFor("ags:proj:check@approval"), "waiting")
	if post.Flags["--target"] != "" || len(optionsOf(post)) != 0 {
		t.Fatalf("navette refuses a dispatch directory past 180 characters, the item must go without actions, got %v", post.Args)
	}
}

func TestAnApprovalIsAnItemOfItsOwnBesideTheProblemOfTheJob(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(brokenPrecheck)
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 2, 0), 30*time.Second)
	failing := onlyPost(t, w.NavettePostsFor("ags:proj:check"), "waiting")

	w.SharedFile(strings.Replace(brokenPrecheck, "prompt: Check.", "prompt: Check twice.", 1))
	w.TickEvery(d, At(19, 10, 2, 30), At(19, 10, 3, 0), 30*time.Second)
	if options := optionsOf(onlyPost(t, w.NavettePostsFor("ags:proj:check@approval"), "waiting")); len(options) != 2 {
		t.Fatalf("expected the changed job to get an approval item of its own, with its actions, got %v", options)
	}
	if posts := w.NavettePostsFor("ags:proj:check"); len(posts) != 1 {
		t.Fatalf("the precheck item of the job stays as it was while the approval waits, got %+v", posts[1:])
	}

	w.MustCLI("approve", "proj/check", "--yes")
	w.TickEvery(d, At(19, 10, 3, 30), At(19, 10, 4, 30), 30*time.Second)
	approval := w.NavettePostsFor("ags:proj:check@approval")
	if len(approval) != 2 || approval[1].Flags["--status"] != "done" || approval[1].Flags["--description"] != "Approved." {
		t.Fatalf("expected the approval to close its own item, got %+v", approval)
	}
	if posts := w.NavettePostsFor("ags:proj:check"); len(posts) != 1 || !slices.Equal(optionsOf(failing), []string{"Relancer", "Diagnostiquer"}) {
		t.Fatalf("the precheck item keeps its own buttons through the approval, got %+v", posts)
	}
	if res := w.CLI("action", "ags:proj:check", "--label", "Itérer"); res.Exit == 0 {
		t.Fatalf("the approval actions never reach the table of the job's item, got %s", res.Stdout)
	}
}

func TestASessionStartedFromTheInboxCannotApproveThroughAddOrNew(t *testing.T) {
	w := New(t)
	w.Env["NAVETTE_DISPATCHED"] = "dispatch:" + w.ProjectDir
	w.SharedFile(checkJob("* * * * *", "Check.", "true"))
	if res := w.CLI("add", w.ProjectDir, "--name", "proj", "--approve"); res.Exit == 0 {
		t.Fatalf("ags add --approve from an inbox session approves jobs nobody was shown, got %s", res.Stdout)
	}
	w.MustCLI("add", w.ProjectDir, "--name", "proj")
	w.MustCLI("new", "proj/extra", "--schedule", "* * * * *", "--prompt", "Run this.")
	pending := w.CLI("approve", "proj", "--json").Stdout
	if !strings.Contains(pending, `"proj/check"`) || !strings.Contains(pending, `"proj/extra"`) {
		t.Fatalf("jobs written by an inbox session wait for the person's approval, got %s", pending)
	}
}

func TestAFailingPrecheckCanBeRerunOrDiagnosedFromTheInbox(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(brokenPrecheck)
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 1, 0), 30*time.Second)
	first := onlyPost(t, w.NavettePostsFor("ags:proj:check"), "waiting")
	resolved, _ := filepath.EvalSymlinks(w.ProjectDir)
	if target := first.Flags["--target"]; target != "dispatch:"+w.ProjectDir && target != "dispatch:"+resolved {
		t.Fatalf("a click must start a session in the project of the job, got target %q", target)
	}

	w.Env["NAVETTE_DISPATCHED"] = "dispatch:" + w.ProjectDir
	for _, args := range [][]string{{"--label", "Diagnostiquer"}, {"--free-text"}} {
		brief := w.MustCLI(append([]string{"action", "ags:proj:check"}, args...)...).Stdout
		if !strings.Contains(brief, "load the ags-doctor skill") || !strings.Contains(brief, `ags action ags:proj:check --label "Relancer"`) {
			t.Fatalf("a diagnosis hands the session the run to read and how to check its fix, got %s", brief)
		}
	}

	w.Tick(d, At(19, 10, 1, 5))
	d.Wait()
	if len(w.NavettePostsFor("ags:proj:check")) != 1 {
		t.Fatalf("a diagnosis under way leaves the item to its session, got %+v", w.NavettePostsFor("ags:proj:check"))
	}

	w.Now = At(19, 10, 1, 10)
	if res := w.CLI("action", "ags:proj:check", "--label", "Relancer"); res.Exit == 0 || !strings.Contains(res.Stdout+res.Stderr, "precheck_error") {
		t.Fatalf("a rerun of a still broken precheck runs it and says it failed, got %s %s", res.Stdout, res.Stderr)
	}
	w.Tick(d, At(19, 10, 1, 20))
	d.Wait()
	reported := onlyPost(t, w.NavettePostsFor("ags:proj:check")[1:], "waiting")
	if !slices.Equal(optionsOf(reported), []string{"Relancer", "Diagnostiquer"}) || reported.Flags["--description"] == first.Flags["--description"] {
		t.Fatalf("the rerun is reported on the item at once, with its buttons back, got %+v", reported.Flags)
	}

	w.Write("fixed", "")
	w.Now = At(19, 10, 1, 30)
	w.MustCLI("action", "ags:proj:check", "--label", "Relancer")
	w.Tick(d, At(19, 10, 1, 40))
	d.Wait()
	if posts := w.NavettePostsFor("ags:proj:check"); posts[len(posts)-1].Flags["--status"] != "done" {
		t.Fatalf("a rerun that passes closes the item, got %+v", posts[len(posts)-1].Flags)
	}
}

func TestAFailingPrecheckOfAProjectTooDeepToDispatchIsPostedWithoutActions(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	deep := filepath.Join(w.Root, strings.Repeat("d", 100), strings.Repeat("e", 100))
	w.Write(filepath.Join(deep, ".ags.yml"), brokenPrecheck)
	w.MustCLI("add", deep, "--name", "proj", "--approve")
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 1, 0), 30*time.Second)

	post := onlyPost(t, w.NavettePostsFor("ags:proj:check"), "waiting")
	if post.Flags["--target"] != "" || len(optionsOf(post)) != 0 || !strings.Contains(post.Flags["--description"], "token=hunter2") || strings.Contains(post.Flags["--description"], "Relancer") {
		t.Fatalf("without a directory to dispatch to, the item still shows the output, without actions, got %v", post.Args)
	}
}

func TestAClickThatChangesNothingGetsItsButtonsBackWithinTheHour(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(strings.Replace(brokenPrecheck, `"* * * * *"`, `"0 10 * * 1"`, 1))
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 30), 30*time.Second)
	onlyPost(t, w.NavettePostsFor("ags:proj:check"), "waiting")

	w.Now = At(19, 10, 5, 0)
	w.MustCLI("action", "ags:proj:check", "--label", "Diagnostiquer")
	w.TickEvery(d, At(19, 10, 5, 30), At(19, 11, 4, 30), 30*time.Second)
	if posts := w.NavettePostsFor("ags:proj:check"); len(posts) != 1 {
		t.Fatalf("the session has the hour to act before the item is offered again, got %d posts", len(posts))
	}
	w.TickEvery(d, At(19, 11, 5, 0), At(19, 11, 6, 0), 30*time.Second)
	again := onlyPost(t, w.NavettePostsFor("ags:proj:check")[1:], "waiting")
	if !slices.Equal(optionsOf(again), []string{"Relancer", "Diagnostiquer"}) {
		t.Fatalf("navette withdrew the buttons on the click: a click that changed nothing gets them back, got %v", again.Args)
	}
}

func TestThePrecheckItemShowsTheEndOfALongOutputAndWhyAgsRefusedIt(t *testing.T) {
	for name, c := range map[string]struct{ precheck, prompt, want string }{
		"error after a long output":     {`"yes progress | head -c 70000; echo authentication failed >&2; exit 2"`, "Check.", "Dernière ligne de sa sortie : `authentication failed`"},
		"output over the limit":         {`"yes item | head -c 70000"`, "Check {precheck.output}", "(exit 0, refusé par ags : precheck output over 64 KiB"},
		"one line longer than the tail": {`"head -c 3000 /dev/zero | tr '\\0' x >&2; echo >&2; exit 2"`, "Check.", "Dernière ligne de sa sortie : `xxxx"},
	} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			w.EnableNavette()
			w.SharedFile(checkJob("* * * * *", c.prompt, c.precheck))
			w.MustCLI("add", w.ProjectDir, "--name", "proj", "--approve")
			d := w.Daemon()
			w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 30), 30*time.Second)

			desc := onlyPost(t, w.NavettePostsFor("ags:proj:check"), "waiting").Flags["--description"]
			if !strings.Contains(desc, c.want) {
				t.Fatalf("expected %q in %q", c.want, desc)
			}
		})
	}
}
