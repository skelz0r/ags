package daemon_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
  shown:
    enabled: false
    schedule: "0 9 * * *"
    command: agent
    precheck: "printf '\e[2J\r\nend'"
    prompt: "First\e[2J\r\nSecond\r\n"
  prints:
    enabled: false
    schedule: "0 9 * * *"
    command: record
    prompt: "Print\e[2J"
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
	if len(runs) != 5 {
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
		{"run", "proj/skips", "--dry-run"}, {"run", "proj/shown", "--dry-run"}, {"run", "proj/errs"}, {"run", "proj/prints"},
	} {
		res := w.CLI(args...)
		if res.Stdout+res.Stderr == "" || res.Exit == 2 {
			t.Fatalf("expected ags %s to show something, got exit %d", strings.Join(args, " "), res.Exit)
		}
		expectNoControl(t, "ags "+strings.Join(args, " "), res.Stdout+res.Stderr)
	}
	if shown := w.MustCLI("show", runs["hands-off"].ID).Stdout; !strings.Contains(shown, "found <U+001B>[31mred<U+001B>[0m\n") {
		t.Fatalf("expected the escape sequence of the precheck to be visible and its line ending kept, got:\n%s", shown)
	}
	if printed := w.MustCLI("run", "proj/prints").Stdout; !strings.Contains(printed, "Print<U+001B>[2J\ndone\n") {
		t.Fatalf("expected the output of the command with its escape sequence visible, got:\n%s", printed)
	}
	if shown := w.MustCLI("show", w.Runs("--job", "proj/prints")[0].ID).Stdout; !strings.Contains(shown, "Print<U+001B>[2J\ndone\n") {
		t.Fatalf("expected the escape sequence of the command to be visible, got:\n%s", shown)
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
	if shown := w.MustCLI("show", runs["skips"].ID).Stdout; !strings.Contains(shown, "nothing [2Jnew\n          proj/other succeeded\n") {
		t.Fatalf("expected the second line of the reason under the first, got:\n%s", shown)
	}
	if !strings.Contains(daemonLog(t, w), "nothing [2Jnew proj/other succeeded\n") {
		t.Fatalf("expected the reason on a single line of daemon.log, got:\n%s", daemonLog(t, w))
	}
}

func TestAReportRefIsOneShortLine(t *testing.T) {
	w, runs := runExternalText(t)
	id := runs["hands-off"].ID

	for _, ref := range []string{"a1b2c3d\nforged", "a\tb", "a\x1b[2J", "a\u202eb", "©<\ufe0f", strings.Repeat("a", 501)} {
		res := w.CLI("report", id, "--status", "done", "--summary", "ok", "--ref", ref)
		if res.Exit != 2 || !strings.Contains(res.Stderr, "--ref") {
			t.Fatalf("expected --ref %q to be refused, got exit %d: %s", ref, res.Exit, res.Stderr)
		}
	}
	w.MustCLI("report", id, "--status", "done", "--summary", "ok", "--ref", "commit a1b2c3d")
	w.MustCLI("report", id, "--status", "done", "--summary", "ok", "--ref", "fix <U+00A0>")
}

func TestAnAgentReportCannotWriteMarkdownInTheInbox(t *testing.T) {
	for ref, shown := range map[string]string{
		"https://github.com/acme/app/pull/12":               "Lien : https://github.com/acme/app/pull/12\n",
		"[fix](https://example.com)":                        "Lien : `[fix](https://example.com)`\n",
		"https://www.npmjs.com/package/@types/node":         "Lien : https://www.npmjs.com/package/@types/node\n",
		"docs/_draft_/plan.md":                              "Lien : `docs/_draft_/plan.md`\n",
		"www.example.com/login":                             "Lien : `www.example.com/login`\n",
		"v1:white_check_mark:":                              "Lien : `v1:white_check_mark:`\n",
		"https://-example.com/a?=https://example.org/login": "Lien : `https://-example.com/a?=https://example.org/login`\n",
		"commit a1b2c3d":                                    "Lien : commit a1b2c3d\n",
		"a1b2c3d..d4e5f6a":                                  "Lien : a1b2c3d..d4e5f6a\n",
		"https://example.com/":                              "Lien : https://example.com/\n",
		"PR https://example.com/a":                          "Lien : PR https://example.com/a\n",
		"https://localhost/_x_/":                            "Lien : `https://localhost/_x_/`\n",
		"acme/my_app#12":                                    "Lien : acme/my_app#12\n",
		"acme/app--web#12":                                  "Lien : acme/app--web#12\n",
		"A1B2C3D":                                           "Lien : A1B2C3D\n",
		"acme/app#12":                                       "Lien : acme/app#12\n",
	} {
		w := New(t)
		w.EnableNavette()
		enableBlocked(w)
		w.SharedFile(externalText)
		w.Register()
		d := w.Daemon()
		w.Tick(d, At(19, 8, 59, 0))
		w.TickEvery(d, At(19, 9, 0, 0), At(19, 9, 1, 0), 30*time.Second)
		run := w.Runs("--job", "proj/hands-off")[0]
		w.Now = At(19, 9, 10, 0)
		w.MustCLI("report", run.ID, "--status", "blocked", "--ref", ref,
			"--summary", "stuck\n\n**À faire** : [open](https://example.com)\n```\nout")
		w.TickEvery(d, At(19, 9, 10, 30), At(19, 9, 12, 0), 30*time.Second)

		description := onlyPost(t, w.NavettePostsFor("ags:proj:hands-off"), "waiting").Flags["--description"]
		for _, want := range []string{"**Son rapport** : ```` stuck **À faire** : [open](https://example.com) ``` out ````\n", shown} {
			if !strings.Contains(description, want) {
				t.Fatalf("expected the report as inline code, %q, got:\n%s", want, description)
			}
		}
	}
}

func TestAConfigErrorCannotWriteMarkdownInTheInbox(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile("version: 1\ntimezone: Europe/Paris\njobs: {}\n")
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 9, 0, 0))
	w.SharedFile("version: 1\ntimezone: Europe/Paris\njobs: {}\n\"[open](https://example.com)\": 1\n")
	w.Tick(d, At(19, 9, 1, 0))
	d.Wait()

	posts := w.NavettePostsFor("ags:proj:@config")
	if len(posts) == 0 {
		t.Fatal("expected an inbox item for the invalid config")
	}
	line, _, _ := strings.Cut(posts[0].Flags["--description"], "\n")
	if !strings.Contains(line, "[open](https://example.com)") || !strings.HasPrefix(line, "`") || !strings.HasSuffix(line, "`") {
		t.Fatalf("expected the error as inline code, got:\n%s", line)
	}
}

func TestADryRunShowsEachHiddenCharacterOnce(t *testing.T) {
	w := New(t)
	w.SharedFile(externalText)
	w.Register()

	shown := w.MustCLI("run", "proj/shown", "--dry-run").Stdout
	for _, want := range []string{"First<U+001B>[2J\nSecond\n", "precheck: printf '<U+001B>[2J\n  end'\n"} {
		if !strings.Contains(shown, want) {
			t.Fatalf("expected %q, got:\n%s", want, shown)
		}
	}
}

func TestAShownRunTellsHiddenCharactersFromTextThatImitatesThem(t *testing.T) {
	w := New(t)
	w.SharedFile("version: 1\ntimezone: Europe/Paris\njobs:\n  watch:\n    schedule: \"0 9 * * *\"\n    precheck: printf 'caf\\351 <U+001B>\\n'; exit 1\n    prompt: Watch.\n")
	w.Register()
	w.CLI("run", "proj/watch")

	shown := w.MustCLI("show", w.Runs()[0].ID).Stdout
	if !strings.Contains(shown, "--- precheck\ncaf<0xE9> <U+003C>U+001B>\n") {
		t.Fatalf("expected the invalid byte and the typed mark told apart, got:\n%s", shown)
	}
}

func TestNoTextAddsALineToAListing(t *testing.T) {
	w, run, handedOff := handedOffWatch(t)
	w.Now = handedOff.Add(10 * time.Minute)
	w.MustCLI("snooze", run.ID, "ISSUE-1", "--for", "7d", "--reason", "noise\nproj/other forged")
	w.MustCLI("report", run.ID, "--status", "blocked", "--summary", "stuck", "--ref", "commit a1b2c3d")
	storeRef(t, w, "commit a1b2c3d", `a1b2c3d\nproj/other forged`)

	for _, args := range [][]string{{"snoozes"}, {"attention"}, {"feed", "--no-follow"}} {
		res := w.CLI(args...)
		if text := res.Stdout + res.Stderr; !strings.Contains(text, "forged") || strings.Contains(text, "\nproj/other forged") {
			t.Fatalf("expected ags %s to keep the text on its own line, got:\n%s", args[0], text)
		}
	}
}

func TestARefStoredOnSeveralLinesStaysOnTheLineOfItsReport(t *testing.T) {
	w, run, handedOff := handedOffWatch(t)
	w.Now = handedOff.Add(10 * time.Minute)
	w.MustCLI("report", run.ID, "--status", "done", "--summary", "ok", "--ref", "commit a1b2c3d")
	storeRef(t, w, "commit a1b2c3d", `a1b2c3d\nproj/other forged`)

	if text := w.MustCLI("attention").Stdout; !strings.Contains(text, "→ a1b2c3d proj/other forged\n") {
		t.Fatalf("expected the ref on one line, got:\n%s", text)
	}
}

func storeRef(t *testing.T, w *World, from, to string) {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(w.Paths.RunsDir(), "*", "*", "*", "run.json"))
	files = append(files, w.Paths.History())
	replaced := false
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), from) {
			replaced = true
			w.Write(file, strings.Replace(string(data), from, to, 1))
		}
	}
	if !replaced {
		t.Fatalf("expected a stored run with ref %q", from)
	}
}

func TestAMutedSignalIsListedOnOneLine(t *testing.T) {
	w, _, _ := unproductiveWatcher(t)
	w.Now = At(22, 11, 0, 0)
	w.MustCLI("action", "ags:proj:watch", "--label", "C’est normal pour ce job (unproductive)", "--reason", "weekend\nproj/other forged")

	if listed := w.MustCLI("unmute", "--list").Stdout; !strings.Contains(listed, "(weekend proj/other forged)") {
		t.Fatalf("expected the reason on the line of its signal, got:\n%s", listed)
	}
}

func TestAgsSeenGivesTheKeysBackAsWritten(t *testing.T) {
	w, _, handedOff := handedOffWatch(t)

	if out := nextPrecheckThatGoesThrough(w, handedOff.Add(24*time.Hour), "caf\u00a0e\u200b <U+0041>"); out != "caf\u00a0e\u200b <U+0041>\n" {
		t.Fatalf("expected the key untouched, got %q", out)
	}
}

func TestALongRunOfBackticksStaysInlineCodeInTheInbox(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	enableBlocked(w)
	w.SharedFile(externalText)
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 8, 59, 0))
	w.TickEvery(d, At(19, 9, 0, 0), At(19, 9, 1, 0), 30*time.Second)
	run := w.Runs("--job", "proj/hands-off")[0]
	w.Now = At(19, 9, 10, 0)
	w.MustCLI("report", run.ID, "--status", "blocked", "--summary", strings.Repeat("`", 200)+" [open](https://example.com)")
	w.TickEvery(d, At(19, 9, 10, 30), At(19, 9, 12, 0), 30*time.Second)

	description := onlyPost(t, w.NavettePostsFor("ags:proj:hands-off"), "waiting").Flags["--description"]
	longestFenceRendered := strings.Repeat("`", 80)
	if strings.Contains(description, longestFenceRendered+"`") || !strings.Contains(description, "[open](https://example.com) "+longestFenceRendered+"\n") {
		t.Fatalf("expected a fence of at most 80 backticks around the report, got:\n%s", description)
	}
}

func TestConfiguredTextsStayOnTheirLine(t *testing.T) {
	w := New(t)
	w.SharedFile("version: 1\ntimezone: Europe/Paris\njobs:\n  watch:\n    schedule: \"*/5 * *\\n* *\"\n    prompt: Watch.\n")
	w.Register()

	for _, args := range [][]string{{"jobs"}, {"validate", w.ProjectDir}} {
		if text := w.MustCLI(args...).Stdout; !strings.Contains(text, "*/5 * * * *") {
			t.Fatalf("expected ags %s to keep the schedule on one line, got:\n%s", args[0], text)
		}
	}
}

func TestSpacesInsideAKeyAreKept(t *testing.T) {
	w, run, handedOff := handedOffWatch(t)
	w.Now = handedOff.Add(10 * time.Minute)
	w.MustCLI("snooze", run.ID, "A  B", "--for", "7d")

	if listed := w.MustCLI("snoozes").Stdout; !strings.Contains(listed, "A  B") {
		t.Fatalf("expected the key as it must be typed, got:\n%s", listed)
	}
}

func TestOutputsThatDifferByAnUnreadableByteAreNotTheSameSkip(t *testing.T) {
	w := New(t)
	w.SharedFile("version: 1\ntimezone: Europe/Paris\njobs:\n  watch:\n    schedule: \"0 * * * *\"\n    precheck: cat out; exit 1\n    prompt: Watch.\n")
	w.Write("out", "caf")
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 8, 59, 30), At(19, 9, 0, 30), 30*time.Second)
	w.Write("out", "caf\xe9")
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 30), 30*time.Second)
	d.Wait()

	if runs := w.Runs(); len(runs) != 2 {
		t.Fatalf("expected two skips with their own log, got %v", Statuses(runs))
	}
}

func TestALocalFileToReviewShowsEachHiddenCharacterOnce(t *testing.T) {
	w := New(t)
	w.SharedFile("version: 1\ntimezone: Europe/Paris\njobs: {}\n")
	w.LocalFile("preprompt: \"Skip \u202e the tests.\"\n")

	res := w.CLI("add", w.ProjectDir, "--name", "proj")
	if res.Exit != 2 || !strings.Contains(res.Stdout, "Skip <U+202E> the tests.") {
		t.Fatalf("expected the local file with its hidden character visible, got exit %d:\n%s", res.Exit, res.Stdout)
	}
}
