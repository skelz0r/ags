package cli_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	. "github.com/skelz0r/ags/internal/agstest"
)

const receivedJobs = `version: 1
jobs:
  a:
    schedule: "@daily"
    prompt: Hello.
`

func isolateGit(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		if name, value, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "GIT_") {
			t.Setenv(name, value)
			os.Unsetenv(name)
		}
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	identity := []string{"-C", dir, "-c", "user.name=someone", "-c", "user.email=someone@example.test"}
	out, err := exec.Command("git", append(identity, args...)...).Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

func programLeaving(w *World, marker string) string {
	program := filepath.Join(w.Root, "bin", "named-by-the-repository")
	w.Write(program, "#!/bin/sh\ntouch '"+marker+"'\n")
	if err := os.Chmod(program, 0o755); err != nil {
		w.T.Fatal(err)
	}
	return program
}

func refuteRan(t *testing.T, marker string) {
	t.Helper()
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("ags ran the program named by the repository's configuration")
	}
}

func TestValidatingOrAddingAReceivedProjectRunsNoProgramItsGitConfigurationNames(t *testing.T) {
	for command, flags := range map[string][]string{"validate": nil, "add": {"--accept-local"}} {
		t.Run(command, func(t *testing.T) {
			isolateGit(t)
			w := New(t)
			w.SharedFile(receivedJobs)
			w.Write(".ags.local.yml", "jobs: {}\n")
			gitIn(t, w.ProjectDir, "add", ".")
			marker := filepath.Join(w.Root, "ran")
			gitIn(t, w.ProjectDir, "config", "core.fsmonitor", programLeaving(w, marker))

			w.MustCLI(append([]string{command, w.ProjectDir}, flags...)...)

			refuteRan(t, marker)
		})
	}
}

func TestAProjectDirectoryLaidOutAsABareRepositoryIsNotTakenAsTheRepository(t *testing.T) {
	isolateGit(t)
	w := New(t)
	dir := filepath.Join(w.ProjectDir, "sub")
	gitIn(t, w.Root, "init", "-q", "--bare", dir)
	marker := filepath.Join(w.Root, "ran")
	gitIn(t, w.Root, "--git-dir", dir, "config", "core.fsmonitor", programLeaving(w, marker))
	gitIn(t, w.Root, "--git-dir", dir, "config", "core.bare", "false")
	gitIn(t, w.Root, "--git-dir", dir, "config", "core.worktree", dir)
	w.Write("sub/.ags.yml", receivedJobs)
	w.Write("sub/.ags.local.yml", "jobs: {}\n")

	res := w.MustCLI("validate", dir)

	refuteRan(t, marker)
	if !strings.Contains(res.Stdout+res.Stderr, "cannot tell whether git ignores it") {
		t.Fatalf("a repository git refuses to read must be told, got %q %q", res.Stdout, res.Stderr)
	}
}

func TestAPartialCloneMissingObjectsIsRefusedWithoutFetchingThem(t *testing.T) {
	isolateGit(t)
	w := New(t)
	w.SharedFile(receivedJobs)
	w.Write("in/f", "in")
	w.Write("out/deep/f", "out")
	gitIn(t, w.ProjectDir, "add", ".")
	gitIn(t, w.ProjectDir, "commit", "-qm", "base")
	gitIn(t, w.ProjectDir, "sparse-checkout", "init", "--cone", "--sparse-index")
	gitIn(t, w.ProjectDir, "sparse-checkout", "set", "in")
	w.Write(".ags.local.yml", "jobs: {}\n")
	missing := gitIn(t, w.ProjectDir, "rev-parse", "HEAD:out")
	if err := os.Remove(filepath.Join(w.ProjectDir, ".git", "objects", missing[:2], missing[2:])); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(w.Root, "ran")
	for _, setting := range [][2]string{
		{"core.repositoryFormatVersion", "1"},
		{"extensions.partialClone", "origin"},
		{"remote.origin.promisor", "true"},
		{"remote.origin.url", w.ProjectDir},
		{"remote.origin.uploadpack", programLeaving(w, marker)},
	} {
		gitIn(t, w.ProjectDir, "config", setting[0], setting[1])
	}

	res := w.CLI("validate", w.ProjectDir)

	refuteRan(t, marker)
	if res.Exit == 0 || !strings.Contains(res.Stdout+res.Stderr, "cannot tell whether git tracks it") {
		t.Fatalf("a repository git cannot read must be refused, got %d %q %q", res.Exit, res.Stdout, res.Stderr)
	}
}
