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

const answeredItem = "ags:proj:watch"

func reportedItem(t *testing.T, status string) (*World, *daemon.Daemon, Run, NavettePost) {
	t.Helper()
	w := New(t)
	w.EnableNavette()
	enableBlocked(w)
	w.SharedFile(healthJob("0 9 * * 1", "agent", "test ! -e nothing || { echo no slot asked; exit 1; }"))
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 8, 59, 0), At(19, 9, 1, 0), 30*time.Second)
	run := w.Runs("--status", "succeeded")[0]
	w.Now = At(19, 9, 10, 0)
	w.MustCLI("report", run.ID, "--status", status, "--summary", "No free slot.")
	w.TickEvery(d, At(19, 9, 10, 30), At(19, 9, 12, 0), 30*time.Second)
	w.Env["NAVETTE_DISPATCHED"] = "dispatch:" + w.ProjectDir
	return w, d, run, onlyPost(t, w.NavettePostsFor(answeredItem), "waiting")
}

func eachReportThatWaits(t *testing.T, check func(t *testing.T, status string)) {
	for _, status := range []string{"blocked", "failed"} {
		t.Run(status, func(t *testing.T) { check(t, status) })
	}
}

func TestAReportThatWaitsForTheUserCanBeAnsweredRerunOrDiagnosedFromTheInbox(t *testing.T) {
	eachReportThatWaits(t, func(t *testing.T, status string) {
		w, _, run, post := reportedItem(t, status)
		resolved, _ := filepath.EvalSymlinks(w.ProjectDir)
		if target := post.Flags["--target"]; target != "dispatch:"+w.ProjectDir && target != "dispatch:"+resolved {
			t.Fatalf("a click or a free text must start a session in the project of the job, got target %q", target)
		}
		if options := optionsOf(post); !slices.Equal(options, []string{"Relancer", "Diagnostiquer"}) {
			t.Fatalf("expected the item to offer a rerun and a diagnosis, got %v", options)
		}
		for _, want := range []string{"**À faire**", "texte libre", "« Relancer »", "« Diagnostiquer »"} {
			if !strings.Contains(post.Flags["--description"], want) {
				t.Fatalf("the item says what can be done from the inbox, expected %q in %q", want, post.Flags["--description"])
			}
		}

		diagnosis := w.MustCLI("action", answeredItem, "--label", "Diagnostiquer").Stdout
		if !strings.Contains(diagnosis, "load the ags-doctor skill") || !strings.Contains(diagnosis, "ags show "+run.ID) {
			t.Fatalf("a diagnosis starts from the run that reported, got %s", diagnosis)
		}
		answer := w.MustCLI("action", answeredItem, "--free-text").Stdout
		for _, want := range []string{"the user's answer", "ags show " + run.ID, "ags run proj/watch", "ags report " + run.ID, "never approved here"} {
			if !strings.Contains(answer, want) {
				t.Fatalf("a free text has the session follow the answer to that run, expected %q in %s", want, answer)
			}
		}
		if strings.Contains(answer, "ags-doctor") {
			t.Fatalf("an answer is not a diagnosis, got %s", answer)
		}
	})
}

func TestAnAnsweredItemIsLeftToItsSessionThenClosedByTheReportOfTheWorkDoneThere(t *testing.T) {
	eachReportThatWaits(t, func(t *testing.T, status string) {
		w, d, run, _ := reportedItem(t, status)
		w.HerdrPane("w1:p2", "w1:t2", "term_b", "idle")
		w.DispatchedInHerdr("w1:p2")
		w.Now = At(19, 9, 20, 0)
		w.MustCLI("action", answeredItem, "--free-text")
		w.TickEvery(d, At(19, 9, 20, 30), At(19, 9, 40, 0), 30*time.Second)
		if posts := w.NavettePostsFor(answeredItem); len(posts) != 1 || !w.HerdrPaneOpen("w1:p2") {
			t.Fatalf("the session keeps its tab and the item while it works, got %d posts, closes %v", len(posts), w.HerdrCloses())
		}

		w.MustCLI("report", run.ID, "--status", "done", "--summary", "Slot freed, audit done.")
		w.TickEvery(d, At(19, 9, 40, 30), At(19, 9, 42, 0), 30*time.Second)
		onlyPost(t, w.NavettePostsFor(answeredItem)[1:], "done")
		if w.HerdrPaneOpen("w1:p2") {
			t.Fatalf("the tab of the answer is closed with the item")
		}
	})
}

func TestAnAnsweredWorkThatFailsAgainWaitsAtOnceWithItsNewReport(t *testing.T) {
	eachReportThatWaits(t, func(t *testing.T, status string) {
		w, d, run, _ := reportedItem(t, status)
		w.Now = At(19, 9, 20, 0)
		w.MustCLI("action", answeredItem, "--free-text")
		w.TickEvery(d, At(19, 9, 20, 30), At(19, 9, 25, 0), 30*time.Second)
		w.MustCLI("report", run.ID, "--status", status, "--summary", "The slot is locked.")
		w.TickEvery(d, At(19, 9, 25, 30), At(19, 9, 26, 0), 30*time.Second)
		again := onlyPost(t, w.NavettePostsFor(answeredItem)[1:], "waiting")
		if !strings.Contains(again.Flags["--description"], "The slot is locked.") || len(optionsOf(again)) != 2 {
			t.Fatalf("expected the new report with its buttons, got %+v", again.Args)
		}
	})
}

func TestAnAnswerThatChangedNothingGetsTheButtonsBackWithinTheHour(t *testing.T) {
	w, d, _, _ := reportedItem(t, "blocked")
	w.Now = At(19, 9, 20, 0)
	w.MustCLI("action", answeredItem, "--free-text")
	w.TickEvery(d, At(19, 9, 20, 30), At(19, 10, 19, 30), 30*time.Second)
	if posts := w.NavettePostsFor(answeredItem); len(posts) != 1 {
		t.Fatalf("the session has the hour to act, got %d posts", len(posts))
	}
	w.TickEvery(d, At(19, 10, 20, 0), At(19, 10, 21, 0), 30*time.Second)
	again := onlyPost(t, w.NavettePostsFor(answeredItem)[1:], "waiting")
	if !slices.Equal(optionsOf(again), []string{"Relancer", "Diagnostiquer"}) {
		t.Fatalf("expected the buttons back, got %v", again.Args)
	}
}

func TestARerunOfAReportThatWaitsLeavesTheItemUntilTheNewAgentReports(t *testing.T) {
	eachReportThatWaits(t, func(t *testing.T, status string) {
		w, d, first, _ := reportedItem(t, status)
		w.Now = At(19, 9, 20, 0)
		w.MustCLI("action", answeredItem, "--label", "Relancer")
		rerun := w.Runs("--status", "succeeded")[0]
		if rerun.ID == first.ID {
			t.Fatalf("expected the job run again, got only %s", first.ID)
		}
		w.TickEvery(d, At(19, 9, 20, 30), At(19, 9, 30, 0), 30*time.Second)
		if posts := w.NavettePostsFor(answeredItem); len(posts) != 1 {
			t.Fatalf("the old report does not wait again while the new agent works, got %+v", posts[1:])
		}

		w.MustCLI("report", rerun.ID, "--status", "blocked", "--summary", "Still no slot.")
		w.TickEvery(d, At(19, 9, 30, 30), At(19, 9, 31, 0), 30*time.Second)
		again := onlyPost(t, w.NavettePostsFor(answeredItem)[1:], "waiting")
		if !strings.Contains(again.Flags["--description"], "Still no slot.") || len(optionsOf(again)) != 2 {
			t.Fatalf("a new blocked report waits at once with its buttons, got %+v", again.Args)
		}

		w.MustCLI("report", rerun.ID, "--status", "done", "--summary", "Audit done.")
		w.TickEvery(d, At(19, 9, 32, 0), At(19, 9, 33, 0), 30*time.Second)
		onlyPost(t, w.NavettePostsFor(answeredItem)[2:], "done")
	})
}

func TestARerunWhosePrecheckFindsNothingToDoGivesTheButtonsBackAtOnce(t *testing.T) {
	w, d, _, _ := reportedItem(t, "blocked")
	w.Write("nothing", "")
	w.Now = At(19, 9, 20, 0)
	w.MustCLI("action", answeredItem, "--label", "Relancer")
	w.TickEvery(d, At(19, 9, 20, 30), At(19, 9, 22, 0), 30*time.Second)
	again := onlyPost(t, w.NavettePostsFor(answeredItem)[1:], "waiting")
	if !slices.Equal(optionsOf(again), []string{"Relancer", "Diagnostiquer"}) {
		t.Fatalf("the report still waits and nothing runs: expected the buttons back, got %v", again.Args)
	}
}

func TestAReportOfAProjectTooDeepToDispatchAnnouncesNoButton(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	enableBlocked(w)
	deep := filepath.Join(w.Root, strings.Repeat("d", 100), strings.Repeat("e", 100))
	os.MkdirAll(deep, 0o755)
	w.Write(filepath.Join(deep, ".ags.yml"), healthJob("0 9 * * 1", "agent", "true"))
	w.MustCLI("add", deep, "--name", "proj", "--approve")
	d := w.Daemon()
	w.TickEvery(d, At(19, 8, 59, 0), At(19, 9, 1, 0), 30*time.Second)
	w.MustCLI("report", w.Runs()[0].ID, "--status", "blocked", "--summary", "No free slot.")
	w.TickEvery(d, At(19, 9, 2, 0), At(19, 9, 3, 0), 30*time.Second)

	post := onlyPost(t, w.NavettePostsFor(answeredItem), "waiting")
	desc := post.Flags["--description"]
	if post.Flags["--target"] != "" || len(optionsOf(post)) != 0 || strings.Contains(desc, "Relancer") || strings.Contains(desc, "texte libre") {
		t.Fatalf("expected no action announced, got %v", post.Args)
	}
	if !strings.Contains(desc, "ags run proj/watch") {
		t.Fatalf("expected the item to say what to do on the Mac, got %q", desc)
	}
}
