package daemon_test

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
	"github.com/skelz0r/ags/internal/daemon"
)

func approvalWaiting(t *testing.T) (*World, *daemon.Daemon, []string) {
	t.Helper()
	w := New(t)
	w.EnableNavette()
	w.SharedFile(checkJob("* * * * *", "Check.", "true"))
	w.MustCLI("add", w.ProjectDir, "--name", "proj")
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)
	post := onlyPost(t, w.NavettePostsFor("ags:proj:check@approval"), "waiting")
	if !strings.Contains(post.Flags["--description"], "charge le skill `ags-config` et passe l'action à `ags action`") {
		t.Fatalf("the item tells the session it starts to go through ags action, got %s", post.Flags["--description"])
	}
	return w, d, optionsOf(post)
}

func TestTheTabOfASessionThatApprovedFromTheInboxIsClosedByTheDaemonOnceTheItemIsClosed(t *testing.T) {
	w, d, options := approvalWaiting(t)
	w.HerdrPane("w1:p1", "w1:t1", "term_a", "working")
	w.DispatchedInHerdr("w1:p1")

	brief := w.MustCLI("action", "ags:proj:check@approval", "--label", options[0]).Stdout
	if !strings.Contains(brief, "do not close this tab") || strings.Contains(brief, "herdr tab close") {
		t.Fatalf("the session leaves its tab to the daemon, got %s", brief)
	}
	w.HerdrPane("w1:p1", "w1:t1", "term_a", "done")
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 1, 30), 30*time.Second)

	if posts := w.NavettePostsFor("ags:proj:check@approval"); posts[len(posts)-1].Flags["--status"] != "done" {
		t.Fatalf("the approval closes the item, got %+v", posts[len(posts)-1].Flags)
	}
	if w.HerdrPaneOpen("w1:p1") || !slices.Equal(w.HerdrCloses(), []string{"tab close w1:t1"}) {
		t.Fatalf("the tab of the session is closed once its item is, got %v", w.HerdrCloses())
	}
}

func TestAClickRunsNothingWhileTheInboxIsOffAndItsItemComesBackWithTheChannel(t *testing.T) {
	w, d, options := approvalWaiting(t)
	on, err := os.ReadFile(w.Paths.MachineConfig())
	if err != nil {
		t.Fatal(err)
	}
	refused := func(when string) {
		t.Helper()
		if res := w.CLI("action", "ags:proj:check@approval", "--label", options[0]); res.Exit == 0 || !strings.Contains(res.Stderr, "nothing run") {
			t.Fatalf("%s: a click on an old item approves nothing, got %+v", when, res)
		}
		if !strings.Contains(w.CLI("approve", "proj", "--json").Stdout, `"proj/check"`) {
			t.Fatalf("%s: the job still waits for its approval", when)
		}
	}

	w.Write(w.Paths.MachineConfig(), strings.Replace(string(on), ", navette]", "]", 1))
	refused("before the daemon sees the channel off")
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 1, 0), 30*time.Second)
	refused("once the daemon saw it")
	w.Write(w.Paths.MachineConfig(), string(on))

	w.TickEvery(d, At(19, 10, 1, 30), At(19, 10, 2, 0), 30*time.Second)
	if again := onlyPost(t, w.NavettePostsFor("ags:proj:check@approval")[1:], "waiting"); !slices.Equal(optionsOf(again), options) {
		t.Fatalf("the item offers its actions again once the channel is back, got %v", optionsOf(again))
	}
	w.MustCLI("action", "ags:proj:check@approval", "--label", options[0])
}

func TestAClickRefusedByAConfigThatCannotBeReadComesBackOnceItIsRepaired(t *testing.T) {
	w, d, options := approvalWaiting(t)
	good, err := os.ReadFile(w.Paths.MachineConfig())
	if err != nil {
		t.Fatal(err)
	}
	w.Write(w.Paths.MachineConfig(), "commands: [")
	if res := w.CLI("action", "ags:proj:check@approval", "--label", options[0]); res.Exit == 0 || !strings.Contains(res.Stderr, "nothing run") {
		t.Fatalf("a job that cannot be read is not approved, got %+v", res)
	}
	w.Write(w.Paths.MachineConfig(), string(good))
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 1, 30), 30*time.Second)
	if again := onlyPost(t, w.NavettePostsFor("ags:proj:check@approval")[1:], "waiting"); !slices.Equal(optionsOf(again), options) {
		t.Fatalf("the item offers its actions again, got %v", optionsOf(again))
	}
}

func TestADiagnosisKeepsItsTabWhenItsRecheckIsRefusedBecauseTheInboxIsOff(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(brokenPrecheck)
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 1, 0), 30*time.Second)
	onlyPost(t, w.NavettePostsFor("ags:proj:check"), "waiting")
	w.HerdrPane("w1:p2", "w1:t2", "term_b", "idle")
	w.DispatchedInHerdr("w1:p2")
	w.MustCLI("action", "ags:proj:check", "--label", "Diagnostiquer")

	on, err := os.ReadFile(w.Paths.MachineConfig())
	if err != nil {
		t.Fatal(err)
	}
	w.Write(w.Paths.MachineConfig(), strings.Replace(string(on), ", navette]", "]", 1))
	if res := w.CLI("action", "ags:proj:check", "--label", "Relancer"); res.Exit == 0 || !strings.Contains(res.Stderr, "channel is off") {
		t.Fatalf("expected the action refused while the channel is off, got %+v", res)
	}
	w.TickEvery(d, At(19, 10, 1, 30), At(19, 10, 1, 30), 30*time.Second)
	if !w.HerdrPaneOpen("w1:p2") {
		t.Fatalf("a session still on an open item keeps its tab, got %v", w.HerdrCloses())
	}
}

func TestADiagnosisLeavesItsTabOpenWhileTheItemIsOpenAndTheDaemonClosesItOnceTheJobIsBack(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(brokenPrecheck)
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 1, 0), 30*time.Second)
	onlyPost(t, w.NavettePostsFor("ags:proj:check"), "waiting")

	w.HerdrPane("w1:p2", "w1:t2", "term_b", "idle")
	w.DispatchedInHerdr("w1:p2")
	brief := w.MustCLI("action", "ags:proj:check", "--label", "Diagnostiquer").Stdout
	if !strings.Contains(brief, "do not close this tab") {
		t.Fatalf("the diagnosis leaves its tab to the daemon, got %s", brief)
	}
	w.Write("fixed", "")
	w.TickEvery(d, At(19, 10, 1, 30), At(19, 10, 1, 30), 30*time.Second)
	if !w.HerdrPaneOpen("w1:p2") || len(w.HerdrCloses()) != 0 {
		t.Fatalf("a fix pushed while the item is still open keeps the session reachable, got %v", w.HerdrCloses())
	}

	w.TickEvery(d, At(19, 10, 2, 0), At(19, 10, 3, 0), 30*time.Second)
	if posts := w.NavettePostsFor("ags:proj:check"); posts[len(posts)-1].Flags["--status"] != "done" {
		t.Fatalf("the job back to green closes the item, got %+v", posts[len(posts)-1].Flags)
	}
	if w.HerdrPaneOpen("w1:p2") {
		t.Fatalf("the tab of the diagnosis is closed with the item, got %v", w.HerdrCloses())
	}
}

func TestTwoSessionsOnTheSameItemAreBothClosedAtItsResolutionWithoutClosingAPaneTheyShare(t *testing.T) {
	w, d, options := approvalWaiting(t)
	w.HerdrPane("w1:p3", "w1:t3", "term_c", "idle")
	w.DispatchedInHerdr("w1:p3")
	w.MustCLI("action", "ags:proj:check@approval", "--label", "Itérer")

	w.HerdrPane("w1:p4", "w1:t4", "term_d", "idle")
	w.HerdrPane("w1:p5", "w1:t4", "term_e", "working")
	w.DispatchedInHerdr("w1:p4")
	w.MustCLI("action", "ags:proj:check@approval", "--label", options[0])
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 1, 30), 30*time.Second)

	if w.HerdrPaneOpen("w1:p3") || w.HerdrPaneOpen("w1:p4") {
		t.Fatalf("every session that acted on the item is closed at its resolution, got %v", w.HerdrCloses())
	}
	if !w.HerdrPaneOpen("w1:p5") || !slices.Contains(w.HerdrCloses(), "pane close w1:p4") {
		t.Fatalf("a tab holding another pane loses only the session's pane, got %v", w.HerdrCloses())
	}
}

func TestABusySessionIsClosedOnlyOnceIdle(t *testing.T) {
	w, d, options := approvalWaiting(t)
	w.HerdrPane("w1:p6", "w1:t6", "term_f", "working")
	w.DispatchedInHerdr("w1:p6")
	w.MustCLI("action", "ags:proj:check@approval", "--label", options[0])
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 2, 0), 30*time.Second)
	if !w.HerdrPaneOpen("w1:p6") || len(w.HerdrCloses()) != 0 {
		t.Fatalf("a session still working keeps its tab, got %v", w.HerdrCloses())
	}

	w.HerdrPane("w1:p6", "w1:t6", "term_f", "idle")
	w.TickEvery(d, At(19, 10, 2, 30), At(19, 10, 2, 30), 30*time.Second)
	if w.HerdrPaneOpen("w1:p6") {
		t.Fatalf("the tab is closed at the first tick the session is idle, got %v", w.HerdrCloses())
	}
}

func TestALateClickOnAResolvedItemIsClosedButAPaneReusedSinceIsLeftAlone(t *testing.T) {
	w, d, options := approvalWaiting(t)
	w.MustCLI("action", "ags:proj:check@approval", "--label", options[0])
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 1, 0), 30*time.Second)

	w.HerdrPane("w1:p7", "w1:t7", "term_g", "idle")
	w.DispatchedInHerdr("w1:p7")
	if res := w.CLI("action", "ags:proj:check@approval", "--label", options[0]); res.Exit == 0 {
		t.Fatalf("a click on a resolved item runs nothing, got %s", res.Stdout)
	}
	w.HerdrPane("w1:p8", "w1:t8", "term_h", "idle")
	w.DispatchedInHerdr("w1:p8")
	w.CLI("action", "ags:proj:check@approval", "--label", options[0])
	w.HerdrPane("w1:p8", "w1:t8", "term_other", "idle")
	w.TickEvery(d, At(19, 10, 1, 30), At(19, 10, 2, 0), 30*time.Second)

	if w.HerdrPaneOpen("w1:p7") {
		t.Fatalf("the session of a late click has nothing left to do and is closed, got %v", w.HerdrCloses())
	}
	if !w.HerdrPaneOpen("w1:p8") {
		t.Fatalf("a pane now running another terminal is not the session's: left alone, got %v", w.HerdrCloses())
	}
}

func TestASessionNotDispatchedByNavetteKeepsItsTab(t *testing.T) {
	w, d, options := approvalWaiting(t)
	w.HerdrPane("w1:p9", "w1:t9", "term_i", "idle")
	w.DispatchedInHerdr("w1:p9")
	delete(w.Env, "NAVETTE_DISPATCHED")

	brief := w.MustCLI("action", "ags:proj:check@approval", "--label", options[0]).Stdout
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 1, 30), 30*time.Second)
	if !w.HerdrPaneOpen("w1:p9") || strings.Contains(brief, "this tab") {
		t.Fatalf("ags action run by hand in a working tab never gets it closed, got %v %s", w.HerdrCloses(), brief)
	}
}
