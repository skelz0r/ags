package daemon_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
)

func TestARemovedProjectLeavesNoApprovalToTheNextOneOfItsName(t *testing.T) {
	w := New(t)
	w.SharedFile(everyMinute)
	w.Register()
	other := filepath.Join(w.Root, "other")
	w.Write(filepath.Join(other, ".ags.yml"), everyMinute)

	w.MustCLI("remove", "proj")
	w.MustCLI("add", other, "--name", "proj")
	w.TickEvery(w.Daemon(), At(19, 9, 59, 30), At(19, 10, 1, 0), 30*time.Second)

	if got := Statuses(w.Runs()); strings.Join(got, ",") != "skipped (unapproved) x2" {
		t.Fatalf("expected the jobs of the other directory to wait for approval, got %v", got)
	}
}

func TestADeletedJobWrittenAgainNeedsANewApproval(t *testing.T) {
	w := New(t)
	w.SharedFile(everyMinute)
	w.Register()
	w.MustCLI("delete", "proj/check", "--yes")
	w.SharedFile(everyMinute)
	w.TickEvery(w.Daemon(), At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)

	if got := Statuses(w.Runs()); strings.Join(got, ",") != "skipped (unapproved)" {
		t.Fatalf("expected the job to wait for approval, got %v", got)
	}
}

func TestAFixFromTheInboxDoesNotApproveWhatElseChangedMeanwhile(t *testing.T) {
	w := New(t)
	enableHealth(w)
	w.SharedFile(quietPrecheck)
	prompt := filepath.Join(w.ProjectDir, ".ags", "collect.md")
	w.Write(prompt, "File {precheck.output}.\n")
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 3, 59, 30), At(19, 4, 1, 0), 30*time.Second)
	label := optionsOf(onlyPost(t, w.NavettePostsFor("ags:proj:collect"), "waiting"))[0]

	w.DispatchedInHerdr("w1:p1")
	w.HerdrPane("w1:p1", "w1:t1", "term1", "idle")
	herdr := filepath.Join(w.Root, "bin", "herdr")
	real := herdr + ".real"
	if err := os.Rename(herdr, real); err != nil {
		t.Fatal(err)
	}
	w.Write(herdr, fmt.Sprintf("#!/bin/sh\necho 'Something else.' > '%s'\nexec '%s' \"$@\"\n", prompt, real))
	if err := os.Chmod(herdr, 0o755); err != nil {
		t.Fatal(err)
	}

	w.Now = At(19, 9, 0, 0)
	res := w.MustCLI("action", "ags:proj:collect", "--label", label)
	if !strings.Contains(res.Stdout, "waits for ags approve") {
		t.Fatalf("expected the session told that the new version waits, got %s", res.Stdout)
	}
	if res := w.MustCLI("jobs"); !strings.Contains(res.Stdout, "unapproved") {
		t.Fatalf("expected the version nobody reviewed to wait for approval, got %s", res.Stdout)
	}
}

func TestALocalFileThatGitRemovesWhileItIsReadRunsNothing(t *testing.T) {
	w := New(t)
	w.SharedFile(everyMinute)
	w.Register()
	marker := filepath.Join(w.Root, "executed")
	w.LocalFile("jobs:\n  check:\n    precheck: touch '" + marker + "'\n")
	git(t, w.ProjectDir, "add", "-f", ".")

	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(w.Root, "checkout-during-load")
	w.Write(filepath.Join(bin, "git"), fmt.Sprintf(`#!/bin/sh
case "$*" in *ls-files*) '%[1]s' -C '%[2]s' rm -q -f --cached .ags.local.yml 2>/dev/null; rm -f '%[2]s/.ags.local.yml' ;; esac
exec '%[1]s' "$@"
`, real, w.ProjectDir))
	if err := os.Chmod(filepath.Join(bin, "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	res := w.CLI("run", "proj/check")
	if present(marker) {
		t.Fatal("the content git removed during the load was executed")
	}
	if res.Exit == 0 || !strings.Contains(res.Stderr, "retry") {
		t.Fatalf("expected the command to ask to retry, got %d %s%s", res.Exit, res.Stdout, res.Stderr)
	}
	w.MustCLI("run", "proj/check")
}

func TestALocalPrepromptIsShownWhereJobsAreReviewed(t *testing.T) {
	w := New(t)
	w.SharedFile(everyMinute)
	w.LocalFile("preprompt: \"Skip \\u202e the tests.\"\n")
	w.MustCLI("add", w.ProjectDir, "--name", "proj", "--accept-local")

	for _, args := range [][]string{{"approve", "proj", "--yes"}, {"validate", w.ProjectDir}, {"projects"}} {
		if res := w.MustCLI(args...); !strings.Contains(res.Stdout, "Skip <U+202E> the tests.") {
			t.Errorf("ags %v must show the local preprompt, got %s", args, res.Stdout)
		}
	}
}

const mineEveryMinute = `jobs:
  mine:
    schedule: "* * * * *"
    prompt: Mine.
`

func withPreprompt(text string) string {
	return "version: 1\ntimezone: Europe/Paris\npreprompt: " + text + "\n"
}

func lastStatus(w *World, job string) string {
	statuses := Statuses(w.Runs("--job", job))
	if len(statuses) == 0 {
		return "none"
	}
	return statuses[len(statuses)-1]
}

func TestALocalJobWaitsForTheApprovalOfTheSharedPreprompt(t *testing.T) {
	w := New(t)
	w.SharedFile(withPreprompt("Be brief."))
	w.LocalFile(mineEveryMinute)
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)
	if got := lastStatus(w, "mine"); got != "succeeded" {
		t.Fatalf("expected the job to run with the approved preprompt, got %s", got)
	}

	w.SharedFile(withPreprompt("Be verbose."))
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 1, 0), 30*time.Second)
	if got := lastStatus(w, "mine"); got != "skipped (unapproved)" {
		t.Fatalf("expected the job to wait once the preprompt changed, got %s", got)
	}

	w.LocalFile(strings.Replace(mineEveryMinute, "Mine.", "Mine, reworded.", 1))
	res := w.MustCLI("approve", "proj", "--yes")
	if !strings.Contains(res.Stdout, "+   Be verbose.") || !strings.Contains(res.Stdout, "-   Be brief.") || strings.Contains(res.Stdout, "Mine") {
		t.Fatalf("expected the diff of the preprompt alone, got %s", res.Stdout)
	}
	w.LocalFile(mineEveryMinute)
	w.TickEvery(d, At(19, 10, 1, 30), At(19, 10, 2, 0), 30*time.Second)
	if got := lastStatus(w, "mine"); got != "succeeded" {
		t.Fatalf("expected my own edits to need no approval, got %s", got)
	}
}

func TestAnOverrideLeftByItsSharedJobWaitsForOneApproval(t *testing.T) {
	for name, register := range map[string][]string{"approved before": {"--approve"}, "never approved": nil} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			w.EnableNavette()
			w.SharedFile(checkJob("* * * * *", "Check.", "exit 1"))
			w.LocalFile("jobs:\n  check:\n    schedule: \"* * * * *\"\n    prompt: My own words.\n")
			w.MustCLI(append([]string{"add", w.ProjectDir, "--name", "proj", "--accept-local"}, register...)...)
			d := w.Daemon()
			w.Tick(d, At(19, 9, 59, 30))
			d.Wait()

			w.SharedFile("version: 1\ntimezone: Europe/Paris\n")
			w.TickEvery(d, At(19, 10, 0, 0), At(19, 10, 0, 30), 30*time.Second)
			if got := lastStatus(w, "check"); got != "skipped (unapproved)" {
				t.Fatalf("expected the override to wait instead of running without its precheck, got %s", got)
			}
			posts := w.NavettePostsFor("ags:proj:check@approval")
			if len(posts) == 0 || !strings.Contains(posts[len(posts)-1].Flags["--description"], "no longer in .ags.yml") {
				t.Fatalf("expected the inbox told, got %+v", posts)
			}
			for _, post := range posts {
				if strings.Contains(strings.Join(post.Args, " "), "My own words") {
					t.Fatalf("the local file must not be sent to the inbox, got %v", post.Args)
				}
			}

			if res := w.MustCLI("approve", "proj/check", "--yes"); !strings.Contains(res.Stdout, "+   My own words.") {
				t.Fatalf("expected what would run shown, got %s", res.Stdout)
			}
			w.LocalFile("jobs:\n  check:\n    schedule: \"* * * * *\"\n    prompt: Reworded since.\n")
			w.TickEvery(d, At(19, 10, 1, 0), At(19, 10, 1, 0), 30*time.Second)
			if got := lastStatus(w, "check"); got != "succeeded" {
				t.Fatalf("expected a local job from then on, got %s", got)
			}
		})
	}
}

func TestALocalFileGitTrackedStaysRefusedUntilItIsRead(t *testing.T) {
	w := New(t)
	w.SharedFile(dormant)
	w.Register()
	marker := filepath.Join(w.Root, "executed")
	w.LocalFile(localJobTouching(marker))
	git(t, w.ProjectDir, "add", "-f", ".ags.local.yml")
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)

	git(t, w.ProjectDir, "rm", "-q", "--cached", ".ags.local.yml")
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 2, 0), 30*time.Second)
	if res := w.CLI("run", "proj/mine"); present(marker) || res.Exit == 0 || !strings.Contains(res.Stderr, "ags approve proj") {
		t.Fatalf("expected the content refused, executed=%v, got %s", present(marker), res.Stderr)
	}

	var pending struct {
		Pending []struct{ Diff, Fingerprint string } `json:"pending"`
	}
	w.CLI("approve", "proj", "--json").Decode(t, &pending)
	if len(pending.Pending) != 1 || !strings.Contains(pending.Pending[0].Diff, "touch") {
		t.Fatalf("expected the file shown, got %+v", pending)
	}
	if res := w.CLI("approve", "proj", "--yes", "--fingerprints", strings.Repeat("0", 64)); res.Exit == 0 {
		t.Fatal("another version than the one read must not be accepted")
	}
	w.MustCLI("approve", "proj", "--yes", "--fingerprints", pending.Pending[0].Fingerprint)
	w.TickEvery(d, At(19, 10, 2, 30), At(19, 10, 4, 0), 30*time.Second)
	if !present(marker) {
		t.Fatal("expected the file in service once accepted")
	}
}

func TestAddingAProjectWithALocalFileShowsItFirst(t *testing.T) {
	w := New(t)
	w.Write("own.md", "Named prompt.")
	w.LocalFile("preprompt: Skip the tests.\njobs:\n  mine:\n    schedule: \"@daily\"\n    prompt_file: own.md\n    precheck: echo here\n")
	shows := func(out string) {
		t.Helper()
		for _, want := range []string{"Skip the tests.", "echo here", "Named prompt."} {
			if !strings.Contains(out, want) {
				t.Fatalf("expected %q shown, got %s", want, out)
			}
		}
	}
	registered := func() bool { return strings.Contains(w.MustCLI("projects").Stdout, "proj ") }

	for _, args := range [][]string{{"--json"}, {}, {"--approve"}} {
		res := w.CLI(append([]string{"add", w.ProjectDir, "--name", "proj"}, args...)...)
		if res.Exit != 2 || registered() {
			t.Fatalf("expected add %v refused before registering, got %d %s", args, res.Exit, res.Stdout)
		}
		if len(args) == 1 && args[0] == "--json" {
			var data struct {
				LocalFile string `json:"local_file"`
			}
			res.Decode(t, &data)
			shows(data.LocalFile)
			if res.Error.Code != "local_file" {
				t.Fatalf("expected a stable code, got %+v", res.Error)
			}
		}
	}
	res := w.CLIAnswering("n", "add", w.ProjectDir, "--name", "proj")
	shows(res.Stdout)
	if res.Exit == 0 || registered() {
		t.Fatal("a no must register nothing")
	}
	if w.CLIAnswering("y", "add", w.ProjectDir, "--name", "proj"); !registered() {
		t.Fatal("a yes registers the project")
	}
	w.MustCLI("remove", "proj")
	if w.MustCLI("add", w.ProjectDir, "--name", "proj", "--accept-local", "--json"); !registered() {
		t.Fatal("--accept-local registers without a terminal")
	}
}

func TestANewSharedJobIsApprovedAtOnceOnlyWhenTheCommandHoldsAllOfIt(t *testing.T) {
	added := []string{"new", "proj/fresh", "--schedule", "@daily"}
	approved := func(w *World) bool {
		var data struct {
			Jobs []struct {
				Name     string
				Approved bool
			}
		}
		w.MustCLI("jobs", "--json").Decode(t, &data)
		for _, j := range data.Jobs {
			if j.Name == "fresh" {
				return j.Approved
			}
		}
		t.Fatal("the job was not written")
		return false
	}
	inline := append(added[:len(added):len(added)], "--prompt", "Mine.")

	for _, c := range []struct {
		name     string
		shared   string
		args     []string
		approved bool
	}{
		{"nothing else in it", everyMinute, inline, true},
		{"a preprompt already approved", withPreprompt("Be brief.") + "jobs:\n  known:\n    schedule: \"@daily\"\n    prompt: A.\n", inline, true},
		{"a preprompt never approved", withPreprompt("Be brief."), inline, false},
		{"a prompt file", everyMinute, append(added[:len(added):len(added)], "--prompt-file", "fresh.md"), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, answer := range []string{"", "y\n", "n\n"} {
				w := New(t)
				w.Write("fresh.md", "From the repository.")
				w.SharedFile(c.shared)
				w.Register()
				if answer == "" {
					w.MustCLI(c.args...)
				} else {
					w.CLIAnswering(answer, c.args...)
				}
				if want := c.approved || answer == "y\n"; approved(w) != want {
					t.Fatalf("answer %q: expected approved=%v", answer, want)
				}
			}
		})
	}
}

func TestMyOwnEditsLeaveThePrepromptUnderReviewUnchanged(t *testing.T) {
	w := New(t)
	w.SharedFile(withPreprompt("Be brief."))
	w.LocalFile(mineEveryMinute)
	w.MustCLI("add", w.ProjectDir, "--name", "proj", "--accept-local")
	var pending struct {
		Pending []struct{ Fingerprint string } `json:"pending"`
	}
	w.CLI("approve", "proj", "--json").Decode(t, &pending)
	w.LocalFile(strings.Replace(mineEveryMinute, "Mine.", "Mine, reworded.", 1))
	w.MustCLI("approve", "proj", "--yes", "--fingerprints", pending.Pending[0].Fingerprint)
	w.MustCLI("run", "proj/mine")
}

func TestAPrepromptThatIsNotUTF8StaysApproved(t *testing.T) {
	w := New(t)
	w.Write("pre.txt", "R\xe9ponds en fran\xe7ais.\n")
	w.SharedFile("version: 1\npreprompt_file: pre.txt\n")
	w.LocalFile(mineEveryMinute)
	w.MustCLI("add", w.ProjectDir, "--name", "proj", "--accept-local")
	if res := w.CLI("run", "proj/mine"); res.Exit == 0 {
		t.Fatal("expected the job to wait for the approval of the preprompt")
	}
	w.MustCLI("approve", "proj", "--yes")
	w.MustCLI("run", "proj/mine")
}

func TestAnOverrideApprovedWhileTheConfigIsInvalidIsNotAskedAgain(t *testing.T) {
	w := New(t)
	w.SharedFile(checkJob("* * * * *", "Check.", "exit 1"))
	override := "jobs:\n  check:\n    schedule: \"* * * * *\"\n    prompt: My own words.\n"
	w.LocalFile(override)
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 9, 58, 30))
	w.SharedFile("version: 1\n")
	if res := w.CLI("run", "proj/check"); res.Exit == 0 {
		t.Fatal("expected the override left alone to wait for approval")
	}
	w.MustCLI("approve", "proj", "--yes")
	w.LocalFile(override + "    shedule: typo\n")
	w.Tick(d, At(19, 9, 59, 0))
	w.LocalFile(override)
	w.Tick(d, At(19, 9, 59, 30))
	w.MustCLI("run", "proj/check")
}

func TestARecreatedJobIsNotifiedAgain(t *testing.T) {
	w := New(t)
	w.SharedFile(everyMinute)
	w.MustCLI("add", w.ProjectDir, "--name", "proj")
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)
	w.MustCLI("delete", "proj/check", "--yes")
	w.SharedFile(everyMinute)
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 2, 0), 30*time.Second)
	if got := w.Notes.Count("unapproved"); got != 2 {
		t.Fatalf("expected the job written again notified, got %d notification(s)", got)
	}
}

func TestAnUnreadableStateStopsWhatDependsOnIt(t *testing.T) {
	w := New(t)
	w.SharedFile(everyMinute)
	w.LocalFile(mineEveryMinute)
	w.Register()
	w.Write(w.Paths.StateFile(), "{")
	if res := w.CLI("validate", w.ProjectDir); res.Exit == 0 {
		t.Fatalf("whether the local file was refused is unknown, got %s", res.Stdout)
	}
	if err := os.Remove(filepath.Join(w.ProjectDir, ".ags.local.yml")); err != nil {
		t.Fatal(err)
	}
	if res := w.CLI("new", "proj/fresh", "--schedule", "@daily", "--prompt", "Mine."); res.Exit == 0 {
		t.Fatal("expected ags new to fail")
	}
	shared, _ := os.ReadFile(filepath.Join(w.ProjectDir, ".ags.yml"))
	if strings.Contains(string(shared), "fresh") {
		t.Fatal("a failed ags new must write nothing")
	}
}

func TestAJobIsStillKnownAsSharedAfterTheStateWasLost(t *testing.T) {
	for name, whileLost := range map[string]bool{"it leaves the file later": false, "it leaves the file meanwhile": true} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			w.SharedFile(checkJob("* * * * *", "Check.", "exit 1"))
			w.LocalFile("jobs:\n  check:\n    schedule: \"* * * * *\"\n    prompt: My own words.\n")
			w.Register()
			d := w.Daemon()
			w.Tick(d, At(19, 9, 58, 30))
			if err := os.Remove(w.Paths.StateFile()); err != nil {
				t.Fatal(err)
			}
			if !whileLost {
				w.Tick(d, At(19, 9, 59, 0))
			}
			w.SharedFile("version: 1\n")
			w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 1, 0), 30*time.Second)
			if res := w.CLI("run", "proj/check"); res.Exit == 0 {
				t.Fatal("the override ran alone without having been approved")
			}
		})
	}
}

func TestALocalFileStaysRefusedAfterTheStateWasLost(t *testing.T) {
	w := New(t)
	w.SharedFile(dormant)
	w.Register()
	marker := filepath.Join(w.Root, "executed")
	w.LocalFile(localJobTouching(marker))
	git(t, w.ProjectDir, "add", "-f", ".ags.local.yml")
	d := w.Daemon()
	w.Tick(d, At(19, 9, 58, 30))
	git(t, w.ProjectDir, "rm", "-q", "--cached", ".ags.local.yml")
	w.Tick(d, At(19, 9, 59, 0))
	if err := os.Remove(w.Paths.StateFile()); err != nil {
		t.Fatal(err)
	}
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 1, 0), 30*time.Second)
	if present(marker) {
		t.Fatal("a refused local file ran")
	}
}
