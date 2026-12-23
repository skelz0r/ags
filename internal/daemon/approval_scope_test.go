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
	w.MustCLI("add", w.ProjectDir, "--name", "proj")

	for _, args := range [][]string{{"approve", "proj", "--yes"}, {"validate", w.ProjectDir}, {"projects"}} {
		if res := w.MustCLI(args...); !strings.Contains(res.Stdout, "Skip <U+202E> the tests.") {
			t.Errorf("ags %v must show the local preprompt, got %s", args, res.Stdout)
		}
	}
}
