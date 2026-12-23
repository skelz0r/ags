package cli_test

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

func TestAProjectRemovedWhileAnotherIsBeingAddedStaysRemoved(t *testing.T) {
	w := New(t)
	w.SharedFile("version: 1\njobs: {}\n")
	w.Register()
	other := filepath.Join(w.Root, "other")
	w.Write(filepath.Join(other, ".ags.yml"), "version: 1\njobs: {}\n")
	w.Write(filepath.Join(other, ".ags.local.yml"), "jobs: {}\n")
	if out, err := exec.Command("git", "init", "-q", other).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	loading, release := filepath.Join(w.Root, "loading"), filepath.Join(w.Root, "release")
	bin := filepath.Join(w.Root, "slow-git")
	w.Write(filepath.Join(bin, "git"), fmt.Sprintf("#!/bin/sh\ntouch '%s'\nwhile [ ! -e '%s' ]; do sleep 0.05; done\nexec '%s' \"$@\"\n", loading, release, git))
	if err := os.Chmod(filepath.Join(bin, "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	added := make(chan Result, 1)
	go func() { added <- w.CLI("add", other, "--name", "other", "--accept-local") }()
	for deadline := time.Now().Add(8 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(loading); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("ags add never loaded the project")
		}
	}
	w.MustCLI("remove", "proj")
	w.Write(release, "")
	if res := <-added; res.Exit != 0 {
		t.Fatalf("ags add failed: %s", res.Stderr)
	}

	registry, err := os.ReadFile(w.Paths.Registry())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(registry), "name: proj") || !strings.Contains(string(registry), "name: other") {
		t.Fatalf("expected only the added project registered, got:\n%s", registry)
	}
}
