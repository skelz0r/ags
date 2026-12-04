package daemon_test

import (
	"os"
	"strings"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
	"github.com/skelz0r/ags/internal/state"
)

func enableBlocked(w *World) {
	w.T.Helper()
	machine, _ := os.ReadFile(w.Paths.MachineConfig())
	w.Write(w.Paths.MachineConfig(), strings.Replace(string(machine), "no_report", "no_report, blocked", 1))
}

func assertInboxFollowsAttention(t *testing.T, w *World, kind, key string, open bool) {
	t.Helper()
	listed := len(itemsOf(readAttention(t, w), kind)) == 1
	posts := w.NavettePostsFor(key)
	waiting := len(posts) > 0 && posts[len(posts)-1].Flags["--status"] == "waiting"
	if listed != open || waiting != open {
		t.Fatalf("expected ags attention to list %s (%v) and its inbox item to wait (%v) alike, got listed %v, posts %+v", kind, open, open, listed, posts)
	}
}

func TestABlockedReportWaitsInTheInboxAsLongAsAgsAttentionListsIt(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	enableBlocked(w)
	w.SharedFile(healthJob("0 9 * * *", "agent", `case "$AGS_SCHEDULED_FOR" in *-19T*) echo mitigation-1;; *) echo "no mitigation removable yet"; exit 1;; esac`))
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 8, 59, 0))
	w.TickEvery(d, At(19, 9, 0, 0), At(19, 9, 1, 0), 30*time.Second)
	run := w.Runs("--status", "succeeded")[0]
	w.Now = At(19, 9, 10, 0)
	w.MustCLI("report", run.ID, "--status", "blocked", "--summary", "Waiting for the go to remove the nginx mitigation.", "--ref", "https://example.com/pr/7")
	w.TickEvery(d, At(19, 9, 10, 30), At(19, 9, 12, 0), 30*time.Second)

	post := onlyPost(t, w.NavettePostsFor("ags:proj:watch"), "waiting")
	for _, want := range []string{"Waiting for the go to remove the nginx mitigation.", "https://example.com/pr/7", "ags show " + run.ID} {
		if !strings.Contains(post.Flags["--description"], want) {
			t.Fatalf("the item says what the agent waits for, expected %q in %q", want, post.Flags["--description"])
		}
	}
	assertInboxFollowsAttention(t, w, "blocked", "ags:proj:watch", true)

	for day := 20; day <= 25; day++ {
		w.TickEvery(d, At(day, 8, 59, 30), At(day, 9, 1, 0), 30*time.Second)
	}
	if skips := w.Runs("--status", "skipped"); len(skips) == 0 {
		t.Fatalf("expected the next days to skip on their precheck, got %v", Statuses(w.Runs()))
	}
	if posts := w.NavettePostsFor("ags:proj:watch"); len(posts) != 1 {
		t.Fatalf("a precheck with nothing to do neither closes nor reposts the blocked item, got %+v", posts)
	}
	assertInboxFollowsAttention(t, w, "blocked", "ags:proj:watch", true)

	w.TickEvery(d, At(26, 9, 10, 30), At(26, 9, 12, 0), 30*time.Second)
	assertInboxFollowsAttention(t, w, "blocked", "ags:proj:watch", false)
}

func TestAJobThatNeedsApprovalAgainGetsANewItemBesideItsOpenHealthItem(t *testing.T) {
	w := New(t)
	enableHealth(w)
	job := healthJob("0 9 * * *", "agent", "echo issue-42")
	w.SharedFile(job)
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 8, 59, 0))
	for day := 19; day <= 23; day++ {
		w.TickEvery(d, At(day, 9, 0, 0), At(day, 9, 1, 0), 30*time.Second)
		run := w.Runs("--status", "succeeded")[0]
		w.Now = At(day, 9, 30, 0)
		w.MustCLI("report", run.ID, "--status", "done", "--summary", "Fixed.", "--ref", "https://errors.example.com/issues/42")
	}
	w.TickEvery(d, At(23, 10, 0, 0), At(23, 10, 1, 0), 30*time.Second)
	loop := w.NavettePostsFor("ags:proj:watch")
	if len(loop) != 1 || !strings.Contains(loop[0].Flags["--title"], "en boucle") {
		t.Fatalf("expected a loop item open for the job, got %+v", loop)
	}

	w.SharedFile(strings.Replace(job, "Handle {precheck.output}.", "Handle {precheck.output} carefully.", 1))
	w.TickEvery(d, At(23, 10, 1, 30), At(23, 10, 2, 0), 30*time.Second)

	approval := onlyPost(t, w.NavettePostsFor("ags:proj:watch@approval"), "waiting")
	if approval.Flags["--title"] != "proj/watch needs approval" || !strings.Contains(approval.Flags["--description"], "carefully") {
		t.Fatalf("expected an approval item of its own showing the diff, got %+v", approval)
	}
	if posts := w.NavettePostsFor("ags:proj:watch"); len(posts) != 1 {
		t.Fatalf("the open loop item stays as it was, got %+v", posts[1:])
	}
}

func TestAnApprovalPostedUnderTheKeyOfItsJobMovesToItsOwnItem(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(checkJob("* * * * *", "Check.", "true"))
	w.MustCLI("add", w.ProjectDir, "--name", "proj")
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)
	onlyPost(t, w.NavettePostsFor("ags:proj:check@approval"), "waiting")

	store, err := state.Open(w.Paths)
	if err != nil {
		t.Fatal(err)
	}
	store.Update(func(st *state.State) error {
		st.Navette["ags:proj:check"] = st.Navette["ags:proj:check@approval"]
		delete(st.Navette, "ags:proj:check@approval")
		return nil
	})
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 1, 0), 30*time.Second)

	legacy := onlyPost(t, w.NavettePostsFor("ags:proj:check"), "done")
	if legacy.Flags["--description"] != "La demande d'approbation a maintenant son propre item." {
		t.Fatalf("the approval item of an older ags closes saying where the approval went, got %q", legacy.Flags["--description"])
	}
	if posts := w.NavettePostsFor("ags:proj:check@approval"); len(posts) != 2 || posts[1].Flags["--status"] != "waiting" {
		t.Fatalf("expected the approval posted again under its own key, got %+v", posts)
	}
}
