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

const argued = "CVE-2026-53246 (kernel SCTP COOKIE_ECHO): not concerned, none of the servers runs an SCTP listener and the module is blacklisted."

func watcherHandingOff(w *World) {
	w.T.Helper()
	enableHealth(w)
	w.SharedFile(healthJob("0 9 * * *", "agent", `test -e go && echo cve || { echo "no new advisory"; exit 1; }`))
	w.Write("go", "")
	w.Register()
}

func reportDays(w *World, d *daemon.Daemon, reports [][2]string) []string {
	w.T.Helper()
	var ids []string
	w.Tick(d, At(18, 8, 59, 0))
	for i, r := range reports {
		day := 19 + i
		w.TickEvery(d, At(day, 9, 0, 0), At(day, 9, 1, 0), 30*time.Second)
		run := w.Runs("--status", "succeeded")[0]
		w.Now = At(day, 9, 30, 0)
		w.MustCLI("report", run.ID, "--status", r[0], "--summary", r[1])
		ids = append(ids, run.ID)
	}
	os.Remove(filepath.Join(w.ProjectDir, "go"))
	return ids
}

func unproductiveWatcher(t *testing.T) (*World, *daemon.Daemon, []string) {
	w := New(t)
	watcherHandingOff(w)
	d := w.Daemon()
	ids := reportDays(w, d, [][2]string{{"blocked", "No access to the advisory feed."}, {"done", "Bumped rack."}, {"nothing", "Rien."}, {"blocked", "Token expired."}})
	w.TickEvery(d, At(22, 10, 0, 0), At(22, 10, 1, 0), 30*time.Second)
	return w, d, ids
}

func TestNothingReportsThatExplainTheirConclusionAreNotUnproductive(t *testing.T) {
	w := New(t)
	watcherHandingOff(w)
	d := w.Daemon()
	reportDays(w, d, [][2]string{{"nothing", argued}, {"done", "Bumped rack, card created."}, {"nothing", argued}, {"nothing", argued}})
	w.TickEvery(d, At(22, 10, 0, 0), At(22, 10, 1, 0), 30*time.Second)

	if posts := w.NavettePostsFor("ags:proj:watch"); len(posts) != 0 {
		t.Fatalf("an agent that analysed and found nothing did its job, got %+v", posts)
	}
	if _, warned := doctorChecks(w)["unproductive proj/watch"]; warned {
		t.Fatalf("ags doctor has nothing to say either, got %+v", doctorChecks(w))
	}
}

func TestBlockedOrEmptyReportsRaiseAnItemListingTheRunsBehindIt(t *testing.T) {
	w, _, ids := unproductiveWatcher(t)

	post := onlyPost(t, w.NavettePostsFor("ags:proj:watch"), "waiting")
	if post.Flags["--title"] != "proj/watch : 3 transmissions sur 4 sans suite, normal ou filtre trop large ?" {
		t.Fatalf("expected the title to say the consequence and ask the question, got %q", post.Flags["--title"])
	}
	desc := post.Flags["--description"]
	for _, want := range []string{"Santé d'une automatisation, pas une tâche", "**Si tu l'ignores**", "**Les runs en cause** (3)",
		"bloqué · `Token expired.`", "rien à faire · `Rien.`", "bloqué · `No access to the advisory feed.`"} {
		if !strings.Contains(desc, want) {
			t.Fatalf("expected %q in the item, got %q", want, desc)
		}
	}
	for i, id := range ids {
		if shown := strings.Contains(desc, id); shown != (i != 1) {
			t.Fatalf("expected the blocked and empty runs in the evidence, not the done one: run %d shown %v in %q", i, shown, desc)
		}
	}
	if options := optionsOf(post); !slices.Equal(options, []string{"Diagnostiquer et corriger", "C’est normal pour ce job (unproductive)", "Rappeler dans 7 jours (unproductive)"}) {
		t.Fatalf("expected the item to offer a diagnosis, to mute and to snooze, got %v", options)
	}
}

func TestMutingASignalClosesTheItemForGood(t *testing.T) {
	w, d, _ := unproductiveWatcher(t)

	w.Now = At(22, 11, 0, 0)
	w.MustCLI("action", "ags:proj:watch", "--label", "C’est normal pour ce job (unproductive)", "--reason", "the feed is down on weekends\n\n[open](https://example.com)")
	w.TickEvery(d, At(22, 11, 0, 0), At(22, 11, 1, 0), 30*time.Second)
	posts := w.NavettePostsFor("ags:proj:watch")
	if len(posts) != 2 || posts[1].Flags["--status"] != "done" || !strings.Contains(posts[1].Flags["--description"], "raison : `the feed is down on weekends [open](https://example.com)`") {
		t.Fatalf("expected the item closed with the reason as inline code, got %+v", posts)
	}

	w.TickEvery(d, At(25, 12, 0, 0), At(25, 12, 2, 0), 30*time.Second)
	if got := len(w.NavettePostsFor("ags:proj:watch")); got != 2 {
		t.Fatalf("a muted signal is not posted again, got %d posts", got)
	}
	if _, warned := doctorChecks(w)["unproductive proj/watch"]; warned {
		t.Fatalf("ags doctor no longer warns about a muted signal")
	}
	w.MustCLI("unmute", "proj/watch")
	w.TickEvery(d, At(25, 12, 2, 30), At(25, 12, 3, 30), 30*time.Second)
	onlyPost(t, w.NavettePostsFor("ags:proj:watch")[2:], "waiting")
}

func TestAClickMadeForASignalTheItemNoLongerShowsSilencesNothing(t *testing.T) {
	w := New(t)
	enableHealth(w)
	w.SharedFile(healthJob("0 9 * * *", "agent", "cat skipped; exit 1"))
	w.Write("skipped", "")
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 8, 59, 30), At(19, 9, 1, 0), 30*time.Second)
	shown := optionsOf(onlyPost(t, w.NavettePostsFor("ags:proj:watch"), "waiting"))

	w.Write("skipped", "warning: the feed refused half of the pages\n")
	w.TickEvery(d, At(20, 8, 59, 30), At(20, 9, 1, 0), 30*time.Second)
	onlyPost(t, w.NavettePostsFor("ags:proj:watch")[1:], "waiting")

	for _, label := range shown[len(shown)-2:] {
		if res := w.CLI("action", "ags:proj:watch", "--label", label); res.Exit == 0 || !strings.Contains(res.Stderr, "nothing run") {
			t.Fatalf("expected %q refused, the item moved on to another signal, got %+v", label, res)
		}
	}
	w.TickEvery(d, At(20, 9, 1, 30), At(20, 9, 3, 0), 30*time.Second)
	if posts := w.NavettePostsFor("ags:proj:watch"); len(posts) != 2 {
		t.Fatalf("expected the item of the new signal left open, got %+v", posts)
	}
}

func TestASnoozedSignalComesBackAfterSevenDaysIfItIsStillThere(t *testing.T) {
	w, d, _ := unproductiveWatcher(t)

	w.Now = At(22, 11, 0, 0)
	w.MustCLI("action", "ags:proj:watch", "--label", "Rappeler dans 7 jours (unproductive)")
	w.TickEvery(d, At(22, 11, 0, 0), At(22, 11, 2, 0), 30*time.Second)
	w.TickEvery(d, At(29, 10, 58, 0), At(29, 10, 59, 30), 30*time.Second)
	posts := w.NavettePostsFor("ags:proj:watch")
	if len(posts) != 2 || posts[1].Flags["--status"] != "done" || !strings.Contains(posts[1].Flags["--description"], "Rappel le 29/10 11:00") {
		t.Fatalf("expected the item closed until the reminder, got %+v", posts)
	}

	w.TickEvery(d, At(29, 11, 0, 0), At(29, 11, 1, 30), 30*time.Second)
	onlyPost(t, w.NavettePostsFor("ags:proj:watch")[2:], "waiting")
}

const quietPrecheck = `version: 1
timezone: Europe/Paris
jobs:
  collect:
    schedule: "0 4 * * *"
    command: record
    precheck: |
      files=$(ls inbox 2>/dev/null) || files=""
      echo "$files"
      test -n "$files"
    prompt_file: .ags/collect.md
`

func TestASilentSkipIsFixedFromTheInboxWithTheDiffItShows(t *testing.T) {
	w := New(t)
	enableHealth(w)
	w.SharedFile(quietPrecheck)
	w.Write(".ags/collect.md", "File {precheck.output}.\n")
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 3, 59, 30), At(19, 4, 1, 0), 30*time.Second)

	post := onlyPost(t, w.NavettePostsFor("ags:proj:collect"), "waiting")
	if !strings.Contains(post.Flags["--description"], "```diff\n") ||
		!strings.Contains(post.Flags["--description"], `+ test -n "$files" || { echo 'rien à faire : test -n "$files" est faux'; exit 1; }`) {
		t.Fatalf("expected the fix shown as a diff, got %q", post.Flags["--description"])
	}
	options := optionsOf(post)
	if len(options) != 4 || !strings.HasPrefix(options[0], "Approuver ce diff (") {
		t.Fatalf("expected the fix offered first, got %v", options)
	}

	w.Now = At(19, 9, 0, 0)
	w.MustCLI("action", "ags:proj:collect", "--label", options[0])
	shared, _ := os.ReadFile(filepath.Join(w.ProjectDir, ".ags.yml"))
	if !strings.Contains(string(shared), `est faux'; exit 1; }`) {
		t.Fatalf("expected the precheck fixed in .ags.yml, got %s", shared)
	}
	w.TickEvery(d, At(19, 9, 0, 0), At(20, 4, 1, 0), time.Minute)

	posts := w.NavettePostsFor("ags:proj:collect")
	if len(posts) != 2 || posts[1].Flags["--status"] != "done" {
		t.Fatalf("expected the item closed and no approval asked for the diff already approved, got %+v", posts)
	}
	if runs := w.Runs("--job", "collect"); !strings.Contains(runs[0].Reason, "rien à faire") {
		t.Fatalf("expected the next skip to say why, got %+v", runs[0])
	}
}

func TestAnArchivedNoticeStaysArchivedWhenAnActionItNeverOfferedIsRefusedWithTheInboxOff(t *testing.T) {
	w := New(t)
	enableHealth(w)
	w.SharedFile(healthJob("0 9 * * *", "agent", "cat skipped; exit 1"))
	w.Write("skipped", "")
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 8, 59, 30), At(19, 9, 1, 0), 30*time.Second)
	onlyPost(t, w.NavettePostsFor("ags:proj:watch"), "waiting")

	on, err := os.ReadFile(w.Paths.MachineConfig())
	if err != nil {
		t.Fatal(err)
	}
	w.Write(w.Paths.MachineConfig(), strings.Replace(string(on), ", navette]", "]", 1))
	if res := w.CLI("action", "ags:proj:watch", "--label", "Relancer"); res.Exit == 0 || !strings.Contains(res.Stderr, "channel is off") {
		t.Fatalf("expected the action refused while the channel is off, got %+v", res)
	}
	w.Write(w.Paths.MachineConfig(), string(on))
	w.TickEvery(d, At(19, 9, 1, 30), At(19, 11, 30, 0), 30*time.Second)
	if posts := w.NavettePostsFor("ags:proj:watch"); len(posts) != 1 {
		t.Fatalf("expected the notice not posted again, got %+v", posts[1:])
	}
}
