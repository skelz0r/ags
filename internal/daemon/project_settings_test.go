package daemon_test

import (
	"os"
	"strings"
	"testing"

	. "github.com/skelz0r/ags/internal/agstest"
)

func settingsCheck(w *World, argv string) (doctorCheck, bool) {
	w.Write(w.Paths.MachineConfig(), "default_command: agent\ncommands:\n  agent:\n    argv: "+argv+"\n")
	c, found := doctorChecks(w)["project settings agent"]
	return c, found
}

func TestDoctorWarnsAboutAClaudeCommandThatRunsTheProjectsHooks(t *testing.T) {
	w := New(t)
	for _, argv := range []string{
		`["claude", "-p", "--output-format", "json"]`,
		`["claude", "-cp"]`,
		`["claude"]`,
		`["~/bin/dclaude", "--print"]`,
		`["/usr/bin/env", "-u", "TERM", "LANG=C", "claude", "-p"]`,
	} {
		if c, found := settingsCheck(w, argv); !found || !c.OK || !c.Warn {
			t.Errorf("expected a warning for %s, got %+v", argv, c)
		}
	}
}

func TestDoctorIsQuietOnceTheCommandChoosesItsSettingSources(t *testing.T) {
	w := New(t)
	for _, argv := range []string{
		`["claude", "-p", "--setting-sources", "user"]`,
		`["claude", "-p", "--setting-sources=user,project"]`,
		`["claude", "-p", "--safe-mode"]`,
		`["claude", "-p", "--bare"]`,
		`["git", "-C", "/work/claude", "log", "-p"]`,
	} {
		if c, found := settingsCheck(w, argv); found {
			t.Errorf("expected no check for %s, got %+v", argv, c)
		}
	}
}

func TestTheStarterConfigLeavesTheProjectsSettingsOut(t *testing.T) {
	w := New(t)
	os.Remove(w.Paths.MachineConfig())
	w.MustCLI("install")
	written, err := os.ReadFile(w.Paths.MachineConfig())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(written), `argv: ["claude", "-p", "--setting-sources", "user", "--output-format", "json"]`) {
		t.Fatalf("expected the starter command to load the user's settings only, got:\n%s", written)
	}
	if c, warned := doctorChecks(w)["project settings claude"]; warned {
		t.Fatalf("expected no warning on the starter config, got %+v", c)
	}
}
