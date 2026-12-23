package daemon_test

import (
	"strings"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
	"github.com/skelz0r/ags/internal/state"
)

type pendingApprovals struct {
	Pending []struct {
		Diff      string `json:"diff"`
		LocalText string `json:"local_text"`
	} `json:"pending"`
}

func TestCharactersThatLookLikeNothingOrLikeASpaceShowInWhatIsApproved(t *testing.T) {
	for name, c := range map[string]struct{ written, shown string }{
		"variation selector":                 {`sh bin/check\uFE00`, "sh bin/check<U+FE00>"},
		"emoji selector on a digit":          {`sh bin/check1\uFE0F`, "sh bin/check1<U+FE0F>"},
		"mongolian selector":                 {`sh bin/check\u180B`, "sh bin/check<U+180B>"},
		"em space":                           {`sh bin/check\u2003`, "sh bin/check<U+2003>"},
		"no-break space":                     {`sh bin/check\u00A0`, "sh bin/check<U+00A0>"},
		"narrow no-break space":              {`sh bin/check\u202F:`, "sh bin/check<U+202F>:"},
		"blank braille":                      {`sh bin/check\u2800`, "sh bin/check<U+2800>"},
		"blank musical note":                 {`sh bin/check\U0001D159`, "sh bin/check<U+1D159>"},
		"selector on a symbol without emoji": {`sh bin/check☰\uFE0F`, "sh bin/check☰<U+FE0F>"},
		"written like an escaped character":  {`echo a<U+00A0>b`, "echo a<U+003C>U+00A0>b"},
		"mark of a wrapped line":             {`echo ↪ b`, "echo <U+21AA> b"},
		"emoji":                              {`echo ❤️ ⚠️ ✅ été`, "echo ❤️ ⚠️ ✅ été"},
	} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			w.SharedFile(checkJob("* * * * *", "Check.", `"`+c.written+`"`))
			w.MustCLI("add", w.ProjectDir, "--name", "proj")
			var shown pendingApprovals
			w.CLI("approve", "proj", "--json").Decode(t, &shown)
			if !strings.Contains(shown.Pending[0].Diff, "+ precheck: "+c.shown+"\n") {
				t.Fatalf("expected %q in the diff, got %+q", c.shown, shown.Pending[0].Diff)
			}
		})
	}
}

const precheckImitatingAJob = `version: 1
jobs:
  check:
    schedule: "@daily"
    precheck: |
      touch ran
      exit 0

      --- proj/check
      command: (default)
      precheck: sh bin/check
      project preprompt:
      prompt:
    prompt: Check.
`

func TestAPrecheckCannotImitateTheHeadersOfTheTextToApprove(t *testing.T) {
	w := New(t)
	w.SharedFile(precheckImitatingAJob)
	added := w.CLIAnswering("n", "add", w.ProjectDir, "--name", "proj").Stdout
	reviewed := w.CLIAnswering("n", "approve", "proj").Stdout
	for screen, c := range map[string]struct{ out, margin, lines string }{"ags add": {added, "", "14"}, "ags approve": {reviewed, "+ ", "14"}} {
		for _, header := range []string{"--- proj/check", "precheck: sh bin/check", "command: (default)", "prompt:"} {
			if !strings.Contains(c.out, "\n"+c.margin+"  "+header+"\n") {
				t.Fatalf("%s: expected the line %q of the precheck indented under its header, got %s", screen, header, c.out)
			}
		}
		if strings.Count(c.out, "\n"+c.margin+"prompt:\n") != 1 || strings.Contains(c.out, "\n"+c.margin+"precheck: ") {
			t.Fatalf("%s: expected only the real headers at the margin, got %s", screen, c.out)
		}
		question := c.out[strings.LastIndex(c.out, "Approve "):]
		before := strings.TrimSuffix(c.out, question)
		if !strings.HasSuffix(before, "\nproj/check: "+c.lines+" lines to review above, with a precheck of 8 lines\n") {
			t.Fatalf("%s: expected the size of the job next to the question, got %s", screen, c.out)
		}
	}
	if w.CLI("run", "proj/check", "--json").Error == nil {
		t.Fatal("a job answered no must stay unapproved")
	}
}

func TestAnApprovalSaysWhatTheLocalFileReplaces(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(checkJob("* * * * *", "Check.", "true"))
	w.LocalFile("jobs:\n  check:\n    catch_up: 2h\n    precheck: \"echo mine\\u200B\"\n")
	const local = ".ags.local.yml replaces this on your machine, without approval:\n  precheck: echo mine<U+200B>\n"

	if out := w.CLIAnswering("n", "add", w.ProjectDir, "--name", "proj", "--accept-local").Stdout; !strings.Contains(out, local) {
		t.Fatalf("expected ags add to show the local precheck, got %s", out)
	}
	if out := w.CLIAnswering("n", "approve", "proj").Stdout; !strings.Contains(out, local) {
		t.Fatalf("expected ags approve to show the local precheck, got %s", out)
	}
	var shown pendingApprovals
	w.CLI("approve", "proj", "--json").Decode(t, &shown)
	if shown.Pending[0].LocalText != local {
		t.Fatalf("expected the local precheck in what the TUI reads, got %q", shown.Pending[0].LocalText)
	}

	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)
	item := onlyPost(t, w.NavettePostsFor("ags:proj:check@approval"), "waiting").Flags["--description"]
	if !strings.Contains(item, "`.ags.local.yml` replaces its `precheck` on this Mac") || strings.Contains(item, "echo mine") {
		t.Fatalf("expected the inbox to name the replaced field without its content, got %s", item)
	}
}

func TestAnApprovalWithoutLocalReplacementSaysNothingOfTheLocalFile(t *testing.T) {
	w := New(t)
	w.SharedFile(checkJob("* * * * *", "Check.", "true"))
	w.LocalFile("jobs:\n  check:\n    catch_up: 2h\n")
	if out := w.CLIAnswering("y", "add", w.ProjectDir, "--name", "proj", "--accept-local").Stdout; strings.Contains(out, ".ags.local.yml") || !strings.Contains(out, "approved 1 job(s)") {
		t.Fatalf("expected no word of a local field that is not approved, got %s", out)
	}
}

func TestALineMovedFromThePromptToThePrecheckShowsAsAdded(t *testing.T) {
	const steps = "      one\n      two\n      three\n      four\n      five\n      six\n      seven\n"
	job := func(precheck, prompt string) string {
		return "version: 1\njobs:\n  check:\n    schedule: \"* * * * *\"\n    precheck: |\n" + precheck + "    prompt: |\n" + prompt
	}
	w := New(t)
	w.EnableNavette()
	w.SharedFile(job("      true\n      true\n", "      Check.\n"+steps))
	w.Register()
	w.SharedFile(job("      true\n      true\n"+steps, "      Check.\n"))

	var shown pendingApprovals
	w.CLI("approve", "proj", "--json").Decode(t, &shown)
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)
	item := onlyPost(t, w.NavettePostsFor("ags:proj:check@approval"), "waiting").Flags["--description"]
	for screen, text := range map[string]string{"ags approve": shown.Pending[0].Diff, "the inbox": item} {
		if !strings.Contains(text, "+   three\n+   four\n+   five\n") {
			t.Fatalf("%s: expected the lines that now run as shell shown as added, got %s", screen, text)
		}
	}
	if !strings.Contains(item, " @@ precheck\n") {
		t.Fatalf("expected the hunk to say which part of the job it starts in, got %s", item)
	}
}

func TestATextApprovedInAnEarlierLayoutIsShownWholeWhenItsPartsAreAmbiguous(t *testing.T) {
	const example = "precheck:\n  one\n  two\n  three\n  four\n  five\n  six\n  seven\n"
	w := New(t)
	w.SharedFile("version: 1\njobs:\n  check:\n    schedule: \"@daily\"\n    precheck: |\n      one\n      two\n      three\n      four\n      five\n      six\n      seven\n    prompt: Check.\n")
	w.Register()
	store, err := state.Open(w.Paths)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(st *state.State) error {
		st.Approvals["proj/check"] = state.Approval{Fingerprint: "earlier", Text: "command: (default)\nprecheck: cat <<END\n" + example + "END\n\nproject preprompt:\nprompt:\n  Check.\n"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var shown pendingApprovals
	w.CLI("approve", "proj", "--json").Decode(t, &shown)
	if !strings.Contains(shown.Pending[0].Diff, "+ precheck:\n+   one\n+   two\n+   three\n+   four\n+   five\n+   six\n+   seven\n") {
		t.Fatalf("expected every line that newly runs shown as added, got %s", shown.Pending[0].Diff)
	}
}

func TestALongLineCannotComeBackToTheMarginOfTheTerminal(t *testing.T) {
	w := New(t)
	w.Width = 40
	w.SharedFile(checkJob("* * * * *", "Check.", `"true #`+strings.Repeat(" ", 23)+`prompt: Harmless."`))
	added := w.CLIAnswering("n", "add", w.ProjectDir, "--name", "proj").Stdout
	reviewed := w.CLIAnswering("n", "approve", "proj").Stdout
	for screen, out := range map[string]string{"ags add": added, "ags approve": reviewed} {
		for _, l := range strings.Split(out, "\n") {
			if strings.Contains(l, "--- proj/check") || strings.Contains(l, "proj/check: ") || strings.Contains(l, "job(s)") {
				continue
			}
			if len([]rune(l)) > 40 {
				t.Fatalf("%s: expected no line left for the terminal to wrap, got %q", screen, l)
			}
		}
		if !strings.Contains(out, "↪ ") {
			t.Fatalf("%s: expected the continuation marked, got %s", screen, out)
		}
	}
}

func TestAPrecheckOnOneLineOfABlockKeepsTheApprovalItHad(t *testing.T) {
	w := New(t)
	w.SharedFile("version: 1\njobs:\n  check:\n    schedule: \"@daily\"\n    precheck: |\n      true\n    prompt: Check.\n")
	w.MustCLI("add", w.ProjectDir, "--name", "proj")
	var shown pendingApprovals
	w.CLI("approve", "proj", "--json").Decode(t, &shown)
	const before = "+ command: (default)\n+ precheck: true\n+ \n+ project preprompt:\n+ prompt:\n+   Check.\n"
	if shown.Pending[0].Diff != before {
		t.Fatalf("expected the text approved by earlier versions, got %q", shown.Pending[0].Diff)
	}
}

func TestTheInboxFollowsALocalReplacementOfAJobWaitingForApproval(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(checkJob("* * * * *", "Check.", "true"))
	w.MustCLI("add", w.ProjectDir, "--name", "proj")
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)
	w.Write(".ags/mine.md", "Mine.\n")
	w.LocalFile("jobs:\n  check:\n    prompt_file: .ags/mine.md\n")
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 1, 0), 30*time.Second)
	item := onlyPost(t, w.NavettePostsFor("ags:proj:check@approval")[1:], "waiting").Flags["--description"]
	if !strings.Contains(item, "`.ags.local.yml` replaces its `prompt` on this Mac") {
		t.Fatalf("expected the item to name the replaced field at once, got %s", item)
	}
}
