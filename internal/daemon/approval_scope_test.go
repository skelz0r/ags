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

			w.SharedFile("version: 1\ntimezone: Europe/Paris\n")
			w.TickEvery(d, At(19, 10, 0, 0), At(19, 10, 0, 30), 30*time.Second)
			if got := lastStatus(w, "check"); got != "skipped (unapproved)" {
				t.Fatalf("expected the override to wait instead of running without its precheck, got %s", got)
			}
			for _, post := range w.NavettePostsFor("ags:proj:check@approval") {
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
	w.LocalFile(localJobTouching(marker) + "\n")
	w.LocalFile(localJobTouching(marker))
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
