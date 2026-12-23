package daemon_test

import (
	"fmt"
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

func manyJobs(count int, fields string) string {
	var b strings.Builder
	b.WriteString("version: 1\ntimezone: Europe/Paris\njobs:\n")
	for i := range count {
		fmt.Fprintf(&b, "  job-%d: {schedule: \"* * * * *\", prompt: Check.%s}\n", i, fields)
	}
	return b.String()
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

func TestASharedFilePastALimitIsAConfigErrorWithAShortMessage(t *testing.T) {
	const long = 70 * 1024
	longKey := strings.Repeat("k", 1000)
	for name, c := range map[string]struct {
		shared  string
		message string
	}{
		"a file too long":           {everyMinute + strings.Repeat("# comment\n", long/10), "over 64 KiB"},
		"a prompt file too long":    {strings.Replace(everyMinute, "prompt: Check.", "prompt_file: long.md", 1), "over 64 KiB"},
		"a preprompt file too long": {everyMinute + "preprompt_file: long.md\n", "over 64 KiB"},
		"too many jobs":             {manyJobs(101, ""), "101 jobs, at most 100"},
		"too many approved files":   {jobCallingAScript("[" + strings.Repeat("a,", 33) + "]"), "33 files, at most 32"},
		"a file approved twice":     {jobCallingAScript("[bin/check, bin/check]"), "listed twice"},
		"too much to approve in all": {manyJobs(100, "") + "preprompt: " + strings.Repeat("p", 20*1024) + "\n",
			"over 1024 KiB to approve"},
		"a script approved under two spellings": {jobCallingAScript("[bin/check, ./bin/check]"), "listed twice"},
		"too much to approve in jobs that fail": {manyJobs(100, ", approve_files: [long-enough.sh, missing.sh]"),
			"over 1024 KiB to approve"},
		"more problems than listed": {"version: 1\njobs:\n  ? " + longKey + "\n  : {" + strings.Repeat("a: 1, ", 5000) + "}\n",
			"more than 50 problems"},
		"repeated keys under many levels": {everyMinute + "deep: " + strings.Repeat("[", 5000) + "{" + strings.Repeat("a,", 10000) + "}" + strings.Repeat("]", 5000) + "\n",
			"more than 50 problems"},
	} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			w.Write("long.md", strings.Repeat("a", long))
			w.Write("bin/check", "true\n")
			w.Write("long-enough.sh", strings.Repeat("a", 60*1024))
			w.SharedFile(c.shared)
			refused(t, w, c.message)
		})
	}
}

func TestTheLimitsLeaveRoomForAHundredJobs(t *testing.T) {
	w := New(t)
	w.SharedFile(manyJobs(100, ""))
	w.Register()
	var listed struct{ Jobs []struct{} }
	w.CLI("jobs", "--json").Decode(t, &listed)
	if len(listed.Jobs) != 100 {
		t.Fatalf("expected every job loaded, got %d", len(listed.Jobs))
	}
}

func TestALongProblemKeepsItsStartAndItsReason(t *testing.T) {
	w := New(t)
	w.SharedFile("version: 1\njobs:\n  ? " + strings.Repeat("k", 5000) + "\n  : {schedule: \"@daily\", prompt: Check.}\n")
	res := w.CLI("validate", w.ProjectDir)
	out := res.Stdout + res.Stderr
	for _, kept := range []string{`invalid job name "kkk`, " […] ", "use [a-z0-9-], at most 40 characters"} {
		if !strings.Contains(out, kept) {
			t.Fatalf("expected %q kept, got %.900s", kept, out)
		}
	}
	if strings.Contains(out, strings.Repeat("k", 400)) {
		t.Fatalf("expected the name cut, got %.900s", out)
	}
}

func TestAMachineCommandThatIsInvalidPastTheListedProblemsIsNotUsable(t *testing.T) {
	w := New(t)
	w.SharedFile(everyMinute)
	w.Register()
	w.Write(w.Paths.MachineConfig(), "commands:\n  noisy:\n    argv: [\"true\"]\n"+strings.Repeat("    ? [a]\n    : 1\n", 60)+"  last:\n    stdin: none\n")
	if res := w.CLI("doctor"); res.Exit == 0 || !strings.Contains(res.Stdout+res.Stderr, "more than 50 problems") {
		t.Fatalf("expected the machine config refused, got %d %.900s%.900s", res.Exit, res.Stdout, res.Stderr)
	}
}

func TestASlowDesktopDoesNotHoldTheTick(t *testing.T) {
	w := New(t)
	w.SharedFile(manyJobs(2, ""))
	w.MustCLI("add", w.ProjectDir, "--name", "proj")
	d := w.Daemon()
	w.Tick(d, At(19, 9, 59, 30))
	release := w.Notes.Block()
	ticked := make(chan struct{})
	go func() {
		defer close(ticked)
		w.Tick(d, At(19, 10, 0, 0))
		w.Tick(d, At(19, 10, 0, 30))
	}()
	select {
	case <-ticked:
	case <-time.After(refusedWithin):
		release()
		t.Fatal("expected the ticks to end while the desktop does not answer")
	}
	release()
	d.Wait()
	if w.Notes.Count("unapproved") != 1 {
		t.Fatalf("expected the notification sent in the end, got %+v", w.Notes.Notes)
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

func TestANotificationWaitingWhenTheDaemonStopsIsStillSent(t *testing.T) {
	w := New(t)
	w.SharedFile(everyMinute)
	w.MustCLI("add", w.ProjectDir, "--name", "proj")
	other := filepath.Join(w.Root, "other")
	w.Write(filepath.Join(other, ".ags.yml"), everyMinute)
	w.MustCLI("add", other, "--name", "other")
	d := w.Daemon()
	w.Tick(d, At(19, 9, 59, 30))
	release := w.Notes.Block()
	w.Tick(d, At(19, 10, 0, 0))
	time.AfterFunc(50*time.Millisecond, release)
	d.Stop()
	if w.Notes.Count("unapproved") != 2 {
		t.Fatalf("expected both notifications sent, got %+v", w.Notes.Notes)
	}
}

func TestJobsOfOneProjectThatNeedApprovalTogetherShareOneNotification(t *testing.T) {
	w := New(t)
	w.SharedFile(manyJobs(7, ""))
	w.MustCLI("add", w.ProjectDir, "--name", "proj")
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 2, 0), 30*time.Second)
	if w.Notes.Count("unapproved") != 1 {
		t.Fatalf("expected one notification, got %+v", w.Notes.Notes)
	}
	note := w.Notes.Notes[0]
	if note.Title != "ags: 7 jobs of proj need approval" || !strings.HasSuffix(note.Message, "and 2 more: run ags approve proj") {
		t.Fatalf("expected the count and the command, got %+v", note)
	}
}

func TestAFixTooLongToShowIsNotOffered(t *testing.T) {
	w := New(t)
	enableHealth(w)
	w.SharedFile("version: 1\ntimezone: Europe/Paris\njobs:\n  watch:\n    schedule: \"0 4 * * *\"\n    prompt: Handle it.\n    precheck: |\n" +
		strings.Repeat("      true || exit 1\n", 400) + "      exit 1\n")
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 3, 59, 30), At(19, 4, 1, 0), 30*time.Second)
	post := onlyPost(t, w.NavettePostsFor("ags:proj:watch"), "waiting")
	if !strings.Contains(post.Flags["--title"], "saute sans dire pourquoi") {
		t.Fatalf("expected the silent skip item, got %q", post.Flags["--title"])
	}
	if strings.Contains(post.Flags["--description"], "```diff") || strings.Contains(strings.Join(optionsOf(post), ","), "Approuver") {
		t.Fatalf("expected no fix to approve, got %v %.600s", optionsOf(post), post.Flags["--description"])
	}
	if len(optionsOf(post)) == 0 {
		t.Fatal("expected the other actions still offered")
	}
}
