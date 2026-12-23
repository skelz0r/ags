package daemon_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	. "github.com/skelz0r/ags/internal/agstest"
)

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
