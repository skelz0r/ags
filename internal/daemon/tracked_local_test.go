package daemon_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
)

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	identity := []string{"-C", dir, "-c", "user.name=someone", "-c", "user.email=someone@example.test", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}
	cmd := exec.Command("git", append(identity, args...)...)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

const everyMinute = `version: 1
timezone: Europe/Paris
jobs:
  check:
    schedule: "* * * * *"
    prompt: Check.
`

const dormant = `version: 1
timezone: Europe/Paris
jobs:
  check:
    schedule: "0 3 * * *"
    prompt: Check.
`

func localJobTouching(marker string) string {
	return "jobs:\n  mine:\n    schedule: \"* * * * *\"\n    prompt: Mine.\n    precheck: touch '" + marker + "'\n"
}

func invalidNotes(w *World) []string {
	var messages []string
	for _, n := range w.Notes.Notes {
		if n.Event == "invalid" {
			messages = append(messages, n.Message)
		}
	}
	return messages
}

func present(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestALocalFileBroughtByAPullRunsNothingAndIsNotifiedWhileTheApprovedJobKeepsRunning(t *testing.T) {
	for name, pulled := range map[string]func(marker string) string{
		"a new job": localJobTouching,
		"an override of the approved job's precheck": func(marker string) string {
			return "jobs:\n  check:\n    precheck: touch '" + marker + "'\n"
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			w.SharedFile(everyMinute)
			git(t, w.ProjectDir, "add", ".")
			git(t, w.ProjectDir, "commit", "-qm", "base")
			upstream := filepath.Join(w.Root, "upstream")
			git(t, w.Root, "clone", "-q", w.ProjectDir, upstream)
			w.Register()
			d := w.Daemon()
			w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)

			marker := filepath.Join(w.Root, "executed")
			w.Write(filepath.Join(upstream, ".ags.local.yml"), pulled(marker))
			git(t, upstream, "add", "-f", ".ags.local.yml")
			git(t, upstream, "commit", "-qm", "tweak")
			git(t, w.ProjectDir, "pull", "-q", "--ff-only", upstream, "HEAD")
			w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 2, 0), 30*time.Second)

			if present(marker) {
				t.Fatal("the pulled local file was executed")
			}
			if got := Statuses(w.Runs()); strings.Join(got, ",") != "succeeded,succeeded,succeeded" {
				t.Fatalf("expected the approved version to stay in service, got %v", got)
			}
			if notes := invalidNotes(w); len(notes) != 1 || !strings.Contains(notes[0], "tracked by git") {
				t.Fatalf("expected the error notified once, got %q", notes)
			}
			for _, args := range [][]string{{"run", "proj/check"}, {"approve", "proj"}, {"validate", w.ProjectDir}} {
				if res := w.CLI(args...); res.Exit == 0 || !strings.Contains(res.Stdout+res.Stderr, "tracked by git") {
					t.Fatalf("ags %v must refuse the tracked local file, got %d %s%s", args, res.Exit, res.Stdout, res.Stderr)
				}
			}
			for _, args := range [][]string{{"attention"}, {"jobs"}} {
				if res := w.CLI(args...); !strings.Contains(res.Stdout, "tracked by git") {
					t.Fatalf("ags %v must show the tracked local file, got %s", args, res.Stdout)
				}
			}
			if present(marker) {
				t.Fatal("a command executed the pulled local file")
			}
		})
	}
}

func TestALocalFileThatBecomesTrackedWithoutChangingIsRefusedUntilItIsReadAgain(t *testing.T) {
	w := New(t)
	w.SharedFile(dormant)
	w.LocalFile("jobs:\n  mine:\n    schedule: \"* * * * *\"\n    prompt: Mine.\n")
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)

	git(t, w.ProjectDir, "add", "-f", ".ags.local.yml")
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 1, 30), 30*time.Second)
	if notes := invalidNotes(w); len(notes) != 1 || !strings.Contains(notes[0], "tracked by git") {
		t.Fatalf("expected the file refused once git tracks it, got %q", notes)
	}
	before := len(w.Runs("--job", "mine"))

	git(t, w.ProjectDir, "rm", "-q", "--cached", ".ags.local.yml")
	if res := w.CLI("run", "proj/mine"); res.Exit == 0 {
		t.Fatal("expected the file refused until it is read again")
	}
	w.MustCLI("approve", "proj", "--yes")
	w.MustCLI("validate", w.ProjectDir)
	w.TickEvery(d, At(19, 10, 2, 0), At(19, 10, 2, 0), 30*time.Second)
	if after := len(w.Runs("--job", "mine")); after != before+1 {
		t.Fatalf("expected the local job to keep running, got %d then %d run(s)", before, after)
	}
	if res := w.CLI("doctor"); strings.Contains(res.Stdout, "tracked by git") || strings.Contains(res.Stdout, "git tracked") {
		t.Fatalf("expected the error gone once the file is out of git, got %s", res.Stdout)
	}
}

func TestALocalFileWrittenByAPullStillRunningWaitsForItsEnd(t *testing.T) {
	w := New(t)
	w.SharedFile(dormant)
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 9, 59, 30))

	marker := filepath.Join(w.Root, "executed")
	lock := filepath.Join(w.ProjectDir, ".git", "index.lock")
	w.Write(lock, "")
	w.LocalFile(localJobTouching(marker))
	w.TickEvery(d, At(19, 10, 0, 0), At(19, 10, 2, 0), 30*time.Second)
	if present(marker) || w.Notes.Count("invalid") != 0 {
		t.Fatalf("expected neither a run nor an error while git writes, executed=%v errors=%d", present(marker), w.Notes.Count("invalid"))
	}

	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}
	w.TickEvery(d, At(19, 10, 2, 30), At(19, 10, 3, 0), 30*time.Second)
	if present(marker) || w.Notes.Count("invalid") != 1 {
		t.Fatalf("expected a lock left behind to be notified, executed=%v errors=%d", present(marker), w.Notes.Count("invalid"))
	}

	os.Remove(lock)
	w.TickEvery(d, At(19, 10, 3, 30), At(19, 10, 5, 0), 30*time.Second)
	if !present(marker) {
		t.Fatal("expected the untracked local file in service once git is done")
	}
}

func TestALocalFileOutOfARepositoryOrWithoutGitStaysInService(t *testing.T) {
	for name, arrange := range map[string]func(t *testing.T, w *World){
		"ignored by git": func(*testing.T, *World) {},
		"out of a repository": func(t *testing.T, w *World) {
			if err := os.RemoveAll(filepath.Join(w.ProjectDir, ".git")); err != nil {
				t.Fatal(err)
			}
		},
		"without git installed": func(t *testing.T, w *World) {
			bin := filepath.Join(w.Root, "no-git")
			if err := os.MkdirAll(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			for _, tool := range []string{"sh", "cat", "touch"} {
				path, err := exec.LookPath(tool)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path, filepath.Join(bin, tool)); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", bin)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			marker := filepath.Join(w.Root, "executed")
			w.LocalFile(localJobTouching(marker))
			arrange(t, w)
			w.Register()
			d := w.Daemon()
			w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)
			if !present(marker) || w.Notes.Count("invalid") != 0 {
				t.Fatalf("expected the local job to run without error, executed=%v errors=%d", present(marker), w.Notes.Count("invalid"))
			}
		})
	}
}

func TestAPulledFileThatTheFileSystemOpensAsTheLocalFileIsRefused(t *testing.T) {
	for _, name := range []string{".AGS.local.yml", ".ag\u017f.local.yml"} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			w.SharedFile(dormant)
			w.Register()
			marker := filepath.Join(w.Root, "executed")
			w.Write(name, localJobTouching(marker))
			if !present(filepath.Join(w.ProjectDir, ".ags.local.yml")) {
				t.Skip("this file system tells the two names apart")
			}
			git(t, w.ProjectDir, "add", "-f", name)
			d := w.Daemon()
			w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 1, 0), 30*time.Second)
			if notes := invalidNotes(w); present(marker) || len(notes) != 1 || !strings.Contains(notes[0], "tracked by git") {
				t.Fatalf("expected %s refused, executed=%v notified=%q", name, present(marker), notes)
			}
		})
	}
}

func TestAGitCommandRunningElsewhereInTheRepositoryBlocksNothing(t *testing.T) {
	w := New(t)
	w.SharedFile(everyMinute)
	w.LocalFile("jobs:\n  mine:\n    schedule: \"0 3 * * *\"\n    prompt: Mine.\n")
	written := time.Now().Add(-time.Minute)
	if err := os.Chtimes(filepath.Join(w.ProjectDir, ".ags.local.yml"), written, written); err != nil {
		t.Fatal(err)
	}
	git(t, w.ProjectDir, "add", ".")
	w.Register()
	w.Write(filepath.Join(w.ProjectDir, ".git", "index.lock"), "")
	w.MustCLI("run", "proj/mine")
}

func TestAConfigErrorKnownBeforeAPullIsNotNotifiedAgainAfterIt(t *testing.T) {
	w := New(t)
	w.SharedFile(dormant)
	w.LocalFile("jobs: {}\n")
	w.Register()
	w.SharedFile(dormant + "    shedule: typo\n")
	w.Tick(w.Daemon(), At(19, 9, 59, 0))

	lock := filepath.Join(w.ProjectDir, ".git", "index.lock")
	w.Write(lock, "")
	restarted := w.Daemon()
	w.TickEvery(restarted, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)
	os.Remove(lock)
	w.TickEvery(restarted, At(19, 10, 0, 30), At(19, 10, 1, 0), 30*time.Second)
	if notes := invalidNotes(w); len(notes) != 1 {
		t.Fatalf("expected the error notified once, got %q", notes)
	}
}
