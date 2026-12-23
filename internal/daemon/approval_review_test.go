package daemon_test

import (
	"strings"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
)

func TestASharedJobTakingTheNameOfAnApprovedLocalOneIsReviewedWhole(t *testing.T) {
	w := New(t)
	w.SharedFile(withPreprompt("Be brief."))
	w.LocalFile(mineEveryMinute)
	w.Register()

	w.SharedFile(withPreprompt("Be brief.") + "jobs:\n  mine:\n    schedule: \"@daily\"\n    prompt: From the repository.\n")
	w.LocalFile("version: 1\n")
	var out struct {
		Pending []struct {
			First bool
			Diff  string
		}
	}
	w.CLI("approve", "proj", "--json").Decode(t, &out)
	if len(out.Pending) != 1 || !out.Pending[0].First || !strings.Contains(out.Pending[0].Diff, "From the repository.") {
		t.Fatalf("expected the shared job shown as never approved, got %+v", out.Pending)
	}
}

func TestAnApprovalClickedOnceAlreadyGivenIsNotCalledAChange(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(withPreprompt("Be brief."))
	w.LocalFile(mineEveryMinute)
	w.MustCLI("add", w.ProjectDir, "--name", "proj", "--accept-local")
	d := w.Daemon()
	w.Tick(d, At(19, 9, 59, 30))
	d.Wait()
	label := optionsOf(onlyPost(t, w.NavettePostsFor("ags:proj:mine@approval"), "waiting"))[0]

	w.MustCLI("approve", "proj", "--yes")
	if res := w.CLI("action", "ags:proj:mine@approval", "--label", label); res.Exit != 0 || !strings.Contains(res.Stdout, "approved proj/mine") {
		t.Fatalf("expected the approval confirmed, got %s%s", res.Stdout, res.Stderr)
	}
}

func TestATextThatWaitsAgainAfterTheJobRanIsNotifiedAgain(t *testing.T) {
	w := New(t)
	w.SharedFile("version: 1\ntimezone: Europe/Paris\n")
	w.LocalFile(mineEveryMinute)
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 9, 59, 30))
	for minute, preprompt := range []string{"Be brief.", "", "Be brief."} {
		shared := "version: 1\ntimezone: Europe/Paris\n"
		if preprompt != "" {
			shared = withPreprompt(preprompt)
		}
		w.SharedFile(shared)
		w.TickEvery(d, At(19, 10, minute, 0), At(19, 10, minute, 30), 30*time.Second)
	}
	if got := w.Notes.Count("unapproved"); got != 2 {
		t.Fatalf("expected each wait notified, got %d notification(s)", got)
	}
}

func TestAddWithoutATerminalPrintsTheLocalFileItRefuses(t *testing.T) {
	w := New(t)
	w.SharedFile(dormant)
	w.LocalFile(mineEveryMinute)
	if res := w.CLI("add", w.ProjectDir, "--name", "proj"); res.Exit != 2 || !strings.Contains(res.Stdout, "Mine.") {
		t.Fatalf("expected the file printed with the refusal, got %d %q", res.Exit, res.Stdout)
	}
}
