package daemon_test

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
)

const refusedWithin = 20 * time.Second

func link(t *testing.T, target, path string) {
	t.Helper()
	os.Remove(path)
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func refused(t *testing.T, w *World, message string) {
	t.Helper()
	done := make(chan Result, 1)
	go func() { done <- w.CLI("validate", w.ProjectDir) }()
	select {
	case res := <-done:
		out := res.Stdout + res.Stderr
		if res.Exit == 0 || !strings.Contains(out, message) {
			t.Fatalf("expected %q, got %d %.600s", message, res.Exit, out)
		}
		if len(out) > 256*1024 {
			t.Fatalf("expected a bounded message, got %d bytes", len(out))
		}
	case <-time.After(refusedWithin):
		t.Fatalf("expected a refusal within %s", refusedWithin)
	}
}

func TestAFileThatIsNotRegularIsRefusedWithoutBeingRead(t *testing.T) {
	const device = "/dev/zero"
	for name, arrange := range map[string]func(t *testing.T, w *World){
		"the shared file": func(t *testing.T, w *World) { link(t, device, filepath.Join(w.ProjectDir, ".ags.yml")) },
		"the local file":  func(t *testing.T, w *World) { link(t, device, filepath.Join(w.ProjectDir, ".ags.local.yml")) },
		"a prompt named by the local file": func(t *testing.T, w *World) {
			link(t, device, filepath.Join(w.ProjectDir, "mine.md"))
			w.LocalFile("jobs:\n  check:\n    prompt_file: mine.md\n")
		},
		"a shared prompt that is a pipe nobody writes to": func(t *testing.T, w *World) {
			if err := syscall.Mkfifo(filepath.Join(w.ProjectDir, "prompt.md"), 0o600); err != nil {
				t.Fatal(err)
			}
			w.SharedFile(strings.Replace(everyMinute, "prompt: Check.", "prompt_file: prompt.md", 1))
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			w.SharedFile(everyMinute)
			arrange(t, w)
			refused(t, w, "not a regular file")
		})
	}
}

func TestAGitEntryThatIsNotAFileNorADirectoryIsIgnored(t *testing.T) {
	w := New(t)
	w.SharedFile(everyMinute)
	w.LocalFile("jobs:\n  check:\n    enabled: true\n")
	dotGit := filepath.Join(w.ProjectDir, ".git")
	if err := os.RemoveAll(dotGit); err != nil {
		t.Fatal(err)
	}
	link(t, "/dev/zero", dotGit)
	done := make(chan Result, 1)
	go func() { done <- w.CLI("validate", w.ProjectDir) }()
	select {
	case res := <-done:
		if res.Exit != 0 {
			t.Fatalf("expected the project used as outside a repository, got %d %s%s", res.Exit, res.Stdout, res.Stderr)
		}
	case <-time.After(refusedWithin):
		t.Fatal("expected an answer without reading the device")
	}
}

func TestAnEditCannotGrowTheFilePastWhatIsReadBack(t *testing.T) {
	w := New(t)
	w.SharedFile(everyMinute)
	w.Register()
	res := w.CLI("new", "proj/long", "--schedule", "@daily", "--prompt", strings.Repeat("a", 70*1024))
	if res.Exit == 0 || !strings.Contains(res.Stdout+res.Stderr, "over 64 KiB") {
		t.Fatalf("expected the edit refused, got %d %.600s%.600s", res.Exit, res.Stdout, res.Stderr)
	}
	w.MustCLI("validate", w.ProjectDir)
}

func TestAProjectPastALimitDoesNotStopTheOthers(t *testing.T) {
	w := New(t)
	w.SharedFile(everyMinute)
	w.Register()
	other := filepath.Join(w.Root, "other")
	w.Write(filepath.Join(other, ".ags.yml"), everyMinute)
	w.MustCLI("add", other, "--name", "other", "--approve")
	link(t, "/dev/zero", filepath.Join(other, ".ags.yml"))
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)
	if got := Statuses(w.Runs("--project", "proj")); strings.Join(got, ",") != "succeeded" {
		t.Fatalf("expected the healthy project to run, got %v", got)
	}
	if w.Notes.Count("invalid") != 1 {
		t.Fatalf("expected the broken one notified once, got %+v", w.Notes.Notes)
	}
}
