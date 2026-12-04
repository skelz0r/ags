package daemon_test

import (
	"strings"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
	"github.com/skelz0r/ags/internal/state"
)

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
