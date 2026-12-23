package daemon_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
)

func symlink(t *testing.T, target, at string) {
	t.Helper()
	if err := os.Symlink(target, at); err != nil {
		t.Fatal(err)
	}
}

func commitAll(t *testing.T, repo string) {
	t.Helper()
	git(t, repo, "add", "-A", "-f", ".")
	git(t, repo, "commit", "-q", "-m", "change")
}

func pullInto(t *testing.T, w *World, change func(clone string)) {
	t.Helper()
	clone := filepath.Join(w.Root, "clone")
	git(t, w.Root, "clone", "-q", w.ProjectDir, clone)
	change(clone)
	commitAll(t, clone)
	git(t, w.ProjectDir, "pull", "-q", "--ff-only", clone, "HEAD")
}

func TestAddingAProjectSaysThatItsLocalFileIsALink(t *testing.T) {
	for name, content := range map[string]string{"to jobs": mineEveryMinute, "to an empty file": ""} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			w.SharedFile(dormant)
			w.Write("conf/jobs.yml", content)
			commitAll(t, w.ProjectDir)
			symlink(t, "conf/jobs.yml", filepath.Join(w.ProjectDir, ".ags.local.yml"))
			res := w.CLI("add", w.ProjectDir, "--name", "proj", "--json")
			if res.Exit == 0 || !strings.Contains(res.Stdout, `a link to \"conf/jobs.yml\"`) {
				t.Fatalf("expected the link shown before registering, got %d %s", res.Exit, res.Stdout)
			}
		})
	}
}

func TestALinkGitTrackedStaysRefusedWhateverItsTargetBecomes(t *testing.T) {
	w := New(t)
	w.SharedFile(dormant)
	w.Register()
	marker := filepath.Join(w.Root, "ran")
	w.Write("conf/jobs.yml", mineEveryMinute)
	symlink(t, "conf/jobs.yml", filepath.Join(w.ProjectDir, ".ags.local.yml"))
	commitAll(t, w.ProjectDir)
	d := w.Daemon()
	w.Tick(d, At(19, 9, 59, 30))
	git(t, w.ProjectDir, "rm", "-q", "--cached", ".ags.local.yml")
	git(t, w.ProjectDir, "commit", "-q", "-m", "untrack")
	pullInto(t, w, func(clone string) { w.Write(filepath.Join(clone, "conf/jobs.yml"), localJobTouching(marker)) })
	w.TickEvery(d, At(19, 10, 0, 0), At(19, 10, 2, 0), 30*time.Second)
	if present(marker) {
		t.Fatal("the job behind the link ran without having been shown")
	}
	w.MustCLI("approve", "proj", "--yes")
	w.MustCLI("run", "proj/mine")
}

func TestALocalFileUnderAGitFileLeadingNowhereIsRefused(t *testing.T) {
	w := New(t)
	w.Write("app/.ags.yml", dormant)
	w.Write("app/.ags.local.yml", mineEveryMinute)
	commitAll(t, w.ProjectDir)
	w.Write("app/.git", "gitdir: ../missing\n")
	res := w.CLI("add", filepath.Join(w.ProjectDir, "app"), "--name", "proj", "--accept-local")
	if res.Exit == 0 || !strings.Contains(res.Stdout+res.Stderr, "cannot tell whether git tracks it") {
		t.Fatalf("expected the file refused, got %d %s%s", res.Exit, res.Stdout, res.Stderr)
	}
}

func TestAPullTurningTheProjectDirectoryIntoALinkBringsNoLocalFile(t *testing.T) {
	w := New(t)
	marker := filepath.Join(w.Root, "ran")
	w.Write(".gitignore", "build\n")
	w.Write("app/.ags.yml", dormant)
	git(t, w.ProjectDir, "add", "-A", ".")
	git(t, w.ProjectDir, "commit", "-q", "-m", "init")
	w.MustCLI("add", filepath.Join(w.ProjectDir, "app"), "--name", "proj", "--approve")
	w.Write("build/app/.ags.yml", dormant)
	w.Write("build/app/.ags.local.yml", localJobTouching(marker))
	d := w.Daemon()
	w.Tick(d, At(19, 9, 59, 30))
	pullInto(t, w, func(clone string) {
		if err := os.RemoveAll(filepath.Join(clone, "app")); err != nil {
			t.Fatal(err)
		}
		symlink(t, "build/app", filepath.Join(clone, "app"))
	})
	w.TickEvery(d, At(19, 10, 0, 0), At(19, 10, 2, 0), 30*time.Second)
	git(t, w.ProjectDir, "reset", "-q", "HEAD~1")
	w.TickEvery(d, At(19, 10, 2, 30), At(19, 10, 4, 0), 30*time.Second)
	if present(marker) {
		t.Fatal("a local file nobody was shown ran")
	}
}

func TestAProjectDirectoryReachedThroughMyOwnLinkKeepsItsLocalFile(t *testing.T) {
	w := New(t)
	w.SharedFile(dormant)
	w.LocalFile(mineEveryMinute)
	w.Register()
	moved := filepath.Join(w.Root, "moved")
	if err := os.Rename(w.ProjectDir, moved); err != nil {
		t.Fatal(err)
	}
	symlink(t, moved, w.ProjectDir)
	w.MustCLI("run", "proj/mine")
}

func TestALocalFileChangedSinceItWasShownIsNotAccepted(t *testing.T) {
	w := New(t)
	w.SharedFile(dormant)
	w.LocalFile(mineEveryMinute)
	var shown struct {
		LocalFingerprint string `json:"local_fingerprint"`
	}
	w.CLI("add", w.ProjectDir, "--name", "proj", "--json").Decode(t, &shown)
	accept := []string{"add", w.ProjectDir, "--name", "proj", "--accept-local", "--local-fingerprint", shown.LocalFingerprint}
	w.LocalFile(strings.Replace(mineEveryMinute, "Mine.", "Something else.", 1))
	if res := w.CLI(accept...); res.Exit == 0 {
		t.Fatal("expected the changed file refused")
	}
	w.LocalFile(mineEveryMinute)
	w.MustCLI(accept...)
}
