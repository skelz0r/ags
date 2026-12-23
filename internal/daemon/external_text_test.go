package daemon_test

import (
	"strings"
	"testing"

	. "github.com/skelz0r/ags/internal/agstest"
)

const externalText = `version: 1
timezone: Europe/Paris
jobs:
  skips:
    schedule: "0 9 * * *"
    precheck: printf 'nothing \033[2Jnew\nproj/other succeeded\n'; exit 1
    prompt: Watch.
  errs:
    schedule: "0 9 * * *"
    precheck: printf '\033]0;title\007boom\n' >&2; exit 3
    prompt: Watch.
  hands-off:
    schedule: "0 9 * * *"
    command: agent
    precheck: printf 'found \033[31mred\033[0m\r\n'
    prompt: "Handle {precheck.output}."
`

func runExternalText(t *testing.T) (*World, map[string]Run) {
	t.Helper()
	w := New(t)
	w.SharedFile(externalText)
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 8, 59, 40))
	w.Tick(d, At(19, 9, 0, 10))
	d.Wait()
	runs := map[string]Run{}
	for _, r := range w.Runs() {
		runs[r.Job] = r
	}
	if len(runs) != 3 {
		t.Fatalf("expected one run per job, got %v", runs)
	}
	return w, runs
}

func expectNoControl(t *testing.T, what, text string) {
	t.Helper()
	if strings.ContainsFunc(text, func(r rune) bool { return r < 0x20 && r != '\n' && r != '\t' || r >= 0x7f && r < 0xa0 }) {
		t.Fatalf("expected no control character in %s, got:\n%q", what, text)
	}
}

func TestNoTextCommandSendsAControlCharacterToTheTerminal(t *testing.T) {
	w, runs := runExternalText(t)
	w.MustCLI("report", runs["hands-off"].ID, "--status", "blocked", "--summary", "needs \x1b[8mhelp\u202e")

	for _, args := range [][]string{
		{"show", runs["skips"].ID}, {"show", runs["errs"].ID}, {"show", runs["hands-off"].ID},
		{"feed", "--no-follow", "--all"}, {"attention"}, {"doctor"}, {"runs"}, {"jobs"},
		{"run", "proj/skips", "--dry-run"}, {"run", "proj/errs"},
	} {
		res := w.CLI(args...)
		expectNoControl(t, "ags "+strings.Join(args, " "), res.Stdout+res.Stderr)
	}
	if shown := w.MustCLI("show", runs["hands-off"].ID).Stdout; !strings.Contains(shown, "found <U+001B>[31mred<U+001B>[0m\n") {
		t.Fatalf("expected the escape sequence of the precheck to be visible and its line ending kept, got:\n%s", shown)
	}
	if feed := w.MustCLI("feed", "--no-follow").Stdout; !strings.Contains(feed, "needs <U+001B>[8mhelp<U+202E>") {
		t.Fatalf("expected the hidden characters of the report to be visible, got:\n%s", feed)
	}
}

func TestTheJSONOutputKeepsTheTextAsWritten(t *testing.T) {
	w, runs := runExternalText(t)

	if log := w.Show(runs["hands-off"].ID)["precheck_log"]; log != "found \x1b[31mred\x1b[0m\r\n" {
		t.Fatalf("expected the raw precheck output, got %q", log)
	}
}

func TestAMultiLineReasonNeitherForgesALogLineNorALineOfShow(t *testing.T) {
	w, runs := runExternalText(t)

	for what, text := range map[string]string{"daemon.log": daemonLog(t, w), "ags show": w.MustCLI("show", runs["skips"].ID).Stdout} {
		expectNoControl(t, what, text)
		if !strings.Contains(text, "proj/other succeeded") || strings.Contains(text, "\nproj/other succeeded\n\n") || strings.Contains(strings.Split(text, "--- ")[0], "\nproj/other") {
			t.Fatalf("expected the second line of the reason to stay under the first in %s, got:\n%s", what, text)
		}
	}
	if !strings.Contains(daemonLog(t, w), "nothing [2Jnew proj/other succeeded\n") {
		t.Fatalf("expected the reason on a single line of daemon.log, got:\n%s", daemonLog(t, w))
	}
}

func TestAReportRefIsOneShortLine(t *testing.T) {
	w, runs := runExternalText(t)
	id := runs["hands-off"].ID

	for _, ref := range []string{"a1b2c3d\nforged", "a\tb", "a\x1b[2J", "a\u202eb", strings.Repeat("a", 501)} {
		res := w.CLI("report", id, "--status", "done", "--summary", "ok", "--ref", ref)
		if res.Exit != 2 || !strings.Contains(res.Stderr, "--ref") {
			t.Fatalf("expected --ref %q to be refused, got exit %d: %s", ref, res.Exit, res.Stderr)
		}
	}
	w.MustCLI("report", id, "--status", "done", "--summary", "ok", "--ref", "commit a1b2c3d")
}
