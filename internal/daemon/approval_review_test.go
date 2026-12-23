package daemon_test

import (
	"os"
	"path/filepath"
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
	if text := w.CLI("attention").Stdout; !strings.Contains(text, "never approved") {
		t.Fatalf("expected the same said by ags attention, got %s", text)
	}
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
	if got := strings.Join(Statuses(w.Runs()), ","); !strings.Contains(got, "succeeded") {
		t.Fatalf("expected the job to run in between, got %s", got)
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

func TestPausingAJobKeepsTheLocalFileRefused(t *testing.T) {
	w := New(t)
	w.SharedFile(everyMinute)
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 9, 58, 30))
	marker := filepath.Join(w.Root, "executed")
	w.LocalFile(localJobTouching(marker))
	git(t, w.ProjectDir, "add", "-f", ".ags.local.yml")
	w.Tick(d, At(19, 9, 59, 0))
	git(t, w.ProjectDir, "rm", "-q", "--cached", ".ags.local.yml")

	res := w.MustCLI("pause", "proj/check")
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 2, 0), 30*time.Second)
	if present(marker) {
		t.Fatal("the pause put a refused local file in service")
	}
	if !strings.Contains(res.Stdout, "ags approve proj shows it") {
		t.Fatalf("expected the file still said refused, got %s", res.Stdout)
	}
	if got := lastStatus(w, "check"); !strings.HasPrefix(got, "skipped (paused)") {
		t.Fatalf("expected the job paused, got %s", got)
	}
	w.MustCLI("approve", "proj", "--yes")
	w.TickEvery(d, At(19, 10, 2, 30), At(19, 10, 4, 0), 30*time.Second)
	if !present(marker) {
		t.Fatal("expected the file in service once accepted")
	}
}

func TestMyEditsOfAnAcceptedLocalFileAreNeverRefused(t *testing.T) {
	for name, asLink := range map[string]bool{"a file": false, "a link to my file": true} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			w.SharedFile(everyMinute)
			w.Register()
			d := w.Daemon()
			w.Tick(d, At(19, 9, 57, 30))
			w.MustCLI("pause", "proj/check")
			w.MustCLI("resume", "proj/check")
			git(t, w.ProjectDir, "add", "-f", ".ags.local.yml")
			w.Tick(d, At(19, 9, 58, 0))
			git(t, w.ProjectDir, "rm", "-q", "--cached", ".ags.local.yml")
			w.Tick(d, At(19, 9, 58, 30))

			w.MustCLI("pause", "proj/check")
			w.MustCLI("approve", "proj", "--yes")
			if asLink {
				local, mine := filepath.Join(w.ProjectDir, ".ags.local.yml"), filepath.Join(w.Root, "mine.yml")
				if err := os.Rename(local, mine); err != nil {
					t.Fatal(err)
				}
				symlink(t, mine, local)
			}
			w.Tick(d, At(19, 9, 59, 0))
			w.MustCLI("resume", "proj/check")
			w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)
			if got := lastStatus(w, "check"); got != "succeeded" {
				t.Fatalf("expected the job resumed, got %s", got)
			}
			w.MustCLI("pause", "proj/check")
			w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 1, 0), 30*time.Second)
			if got := lastStatus(w, "check"); got != "skipped (paused)" {
				t.Fatalf("expected the job paused, got %s", got)
			}
		})
	}
}

func TestALocalFileRefusedWhileADeletionAsksIsNotAccepted(t *testing.T) {
	marker := "executed"
	withOld := func(jobs string) string {
		return jobs + "  old:\n    schedule: \"@daily\"\n    prompt: Old.\n"
	}
	for name, accepted := range map[string]func(string) string{
		"another content takes its place": func(string) string { return withOld("jobs:\n") },
		"the same content is refused":     withOld,
	} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			ran := filepath.Join(w.Root, marker)
			w.SharedFile(dormant)
			w.LocalFile(accepted(localJobTouching(ran)))
			w.Register()
			d := w.Daemon()

			res := w.CLIAnsweringAfter(func() {
				w.LocalFile(withOld(localJobTouching(ran)))
				git(t, w.ProjectDir, "add", "-f", ".ags.local.yml")
				w.CLI("jobs")
				w.CLI("validate", w.ProjectDir)
				git(t, w.ProjectDir, "rm", "-q", "--cached", ".ags.local.yml")
			}, "y", "delete", "proj/old")
			w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 2, 0), 30*time.Second)
			left, _ := os.ReadFile(filepath.Join(w.ProjectDir, ".ags.local.yml"))
			if present(ran) || res.Exit == 0 || string(left) != withOld(localJobTouching(ran)) {
				t.Fatalf("expected the deletion stopped and nothing written, got %d, executed=%v, file %q", res.Exit, present(ran), left)
			}
		})
	}
}

func TestALinkToAMissingFileDoesNotStopAnEdit(t *testing.T) {
	w := New(t)
	w.SharedFile(everyMinute)
	w.Register()
	symlink(t, filepath.Join(w.Root, "absent.yml"), filepath.Join(w.ProjectDir, ".ags.local.yml"))
	w.MustCLI("pause", "proj/check")
	expectPaused(t, w)
}

func expectPaused(t *testing.T, w *World) {
	t.Helper()
	if data, _ := os.ReadFile(filepath.Join(w.ProjectDir, ".ags.local.yml")); !strings.Contains(string(data), "enabled: false") {
		t.Fatalf("expected the pause written, got %q", data)
	}
}

func TestATrackedLinkStaysRefusedOnceItsTargetCanBeRead(t *testing.T) {
	for name, before := range map[string]string{"too long before": strings.Repeat("# too long\n", 10000), "missing before": ""} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			w.SharedFile(dormant)
			w.Register()
			marker, target := filepath.Join(w.Root, "executed"), filepath.Join(w.Root, "target.yml")
			if before != "" {
				w.Write(target, before)
			}
			symlink(t, target, filepath.Join(w.ProjectDir, ".ags.local.yml"))
			git(t, w.ProjectDir, "add", "-f", ".ags.local.yml")
			d := w.Daemon()
			w.Tick(d, At(19, 9, 58, 30))
			git(t, w.ProjectDir, "rm", "-q", "--cached", ".ags.local.yml")
			w.Write(target, localJobTouching(marker))
			w.TickEvery(d, At(19, 9, 59, 0), At(19, 10, 2, 0), 30*time.Second)
			if present(marker) {
				t.Fatal("a refused link ran once its target could be read")
			}
		})
	}
}

func TestAPauseThatCreatesTheLocalFileNeedsNoApproval(t *testing.T) {
	w := New(t)
	w.SharedFile(everyMinute)
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 9, 58, 30))
	w.LocalFile("")
	git(t, w.ProjectDir, "add", "-f", ".ags.local.yml")
	w.Tick(d, At(19, 9, 59, 0))
	git(t, w.ProjectDir, "rm", "-q", "-f", "--cached", ".ags.local.yml")
	if err := os.Remove(filepath.Join(w.ProjectDir, ".ags.local.yml")); err != nil {
		t.Fatal(err)
	}
	w.SharedFile(everyMinute + "    shedule: typo\n")
	w.MustCLI("pause", "proj/check")
	expectPaused(t, w)
	w.SharedFile(everyMinute)
	w.MustCLI("resume", "proj/check")
}
