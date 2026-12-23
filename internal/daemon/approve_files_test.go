package daemon_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
)

func jobCallingAScript(declared string) string {
	return checkJob("* * * * *", "Check.", "sh bin/check") + "    approve_files: " + declared + "\n"
}

func TestAChangedScriptDeclaredByTheJobNeedsANewApproval(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.Write("bin/check", "echo v1\n")
	w.SharedFile(jobCallingAScript("[bin/check]"))
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)

	marker := filepath.Join(w.Root, "executed")
	w.Write("bin/check", "touch '"+marker+"'\n")
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 1, 0), 30*time.Second)
	if got := Statuses(w.Runs()); present(marker) || strings.Join(got, ",") != "succeeded,skipped (unapproved)" {
		t.Fatalf("expected the job stopped until approved, executed=%v runs=%v", present(marker), got)
	}
	posts := w.NavettePostsFor("ags:proj:check@approval")
	if len(posts) == 0 || !strings.Contains(posts[0].Flags["--description"], "-   echo v1\n") {
		t.Fatalf("expected the diff of the script in the inbox item, got %+v", posts)
	}

	w.MustCLI("approve", "proj", "--yes")
	w.TickEvery(d, At(19, 10, 1, 30), At(19, 10, 2, 0), 30*time.Second)
	if !present(marker) {
		t.Fatal("expected the approved script to run")
	}
}

func TestAScriptChangedWhileAnInvalidConfigKeepsTheLastVersionDoesNotRun(t *testing.T) {
	w := New(t)
	w.Write("bin/check", "echo v1\n")
	w.SharedFile(jobCallingAScript("[bin/check]"))
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)

	marker := filepath.Join(w.Root, "executed")
	w.Write("bin/check", "touch '"+marker+"'\n")
	w.SharedFile(jobCallingAScript("[bin/check]") + "    shedule: typo\n")
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 1, 0), 30*time.Second)
	if got := Statuses(w.Runs()); present(marker) || strings.Join(got, ",") != "succeeded,skipped (unapproved)" {
		t.Fatalf("expected the changed script not to run, executed=%v runs=%v", present(marker), got)
	}
}

func TestAPrecheckThatChangesADeclaredScriptStopsTheCommand(t *testing.T) {
	w := New(t)
	w.Write("bin/report", "echo v1\n")
	w.SharedFile(checkJob("* * * * *", "Run bin/report.", "\"test ! -e broken || exit 3; touch $AGS_STAGED_STATE_DIR/seen; echo echo v2 > bin/report\"") + "    approve_files: [bin/report]\n")
	w.Register()
	w.Write("broken", "")
	w.CLI("run", "proj/check")
	if out := w.CLI("attention", "--json").Stdout; !strings.Contains(out, "precheck_error") {
		t.Fatalf("expected the crash of the precheck listed, got %s", out)
	}
	removeFile(t, w, "broken")
	w.Now = w.Now.Add(time.Minute)
	if res := w.CLI("run", "proj/check"); !strings.Contains(res.Stdout, "skipped (unapproved)") {
		t.Fatalf("expected the command not started, got %d %s%s", res.Exit, res.Stdout, res.Stderr)
	}
	runs := w.Runs("--status", "skipped (unapproved)")
	if len(runs) != 1 {
		t.Fatalf("expected the run listed as unapproved, got %v", Statuses(w.Runs()))
	}
	if present(filepath.Join(w.Paths.JobsDir(), "proj", "check", "seen")) {
		t.Fatal("expected what the precheck found kept for the next run")
	}
	if out := w.CLI("attention", "--json").Stdout; strings.Contains(out, "precheck_error") {
		t.Fatalf("expected the crash settled by the precheck that passed since, got %s", out)
	}
}

func TestAPrecheckThatChangesADeclaredScriptIsReportedHoweverItEnds(t *testing.T) {
	for name, c := range map[string]struct{ exit, status, field string }{
		"it lets the job run":       {"0", "skipped (unapproved)", "reason"},
		"it finds nothing to do":    {"1", "skipped (unapproved)", "reason"},
		"it fails":                  {"3", "precheck_error (precheck exit 3)", "warnings"},
		"its source is unavailable": {"75", "skipped (unavailable)", "warnings"},
	} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			w.Write("bin/check", "echo v1\n")
			w.SharedFile(checkJob("* * * * *", "Check.", "\"touch $AGS_STAGED_STATE_DIR/seen; echo echo v2 > bin/check; sh bin/check; exit "+c.exit+"\"") + "    approve_files: [bin/check]\n")
			w.Register()
			w.CLI("run", "proj/check")
			if got := Statuses(w.Runs()); strings.Join(got, ",") != c.status {
				t.Fatalf("expected %s, got %v", c.status, got)
			}
			run := w.Runs()[0]
			said := map[string]string{"reason": run.Reason, "warnings": strings.Join(run.Warnings, "\n")}[c.field]
			if !strings.Contains(said, "changed during the precheck, which may have run it unapproved") {
				t.Fatalf("expected the %s to say the new script may have run, got %+v", c.field, run)
			}
			if present(filepath.Join(w.Paths.JobsDir(), "proj", "check", "seen")) {
				t.Fatal("expected what an unapproved script staged not to be promoted")
			}
		})
	}
}

func TestAPrecheckThatUpdatesTheCheckoutCanStillRunTheApprovedScripts(t *testing.T) {
	w := New(t)
	w.Write("bin/check", "sh \"$AGS_APPROVED_DIR/lib/feed\"\n")
	w.Write("lib/feed", "echo approved > \"$AGS_JOB_STATE_DIR/ran\"\n")
	w.SharedFile(checkJob("* * * * *", "Check.", "'echo \"echo pulled > ran\" | tee bin/check > lib/feed; sh \"$AGS_APPROVED_DIR/bin/check\"'") + "    approve_files: [bin/check, " + filepath.Join(w.ProjectDir, "lib/feed") + "]\n")
	w.Register()
	w.CLI("run", "proj/check")
	ran, _ := os.ReadFile(filepath.Join(w.Paths.JobsDir(), "proj", "check", "ran"))
	if string(ran) != "approved\n" || present(filepath.Join(w.ProjectDir, "ran")) {
		t.Fatalf("expected only the approved scripts run, got %q, runs %v", ran, Statuses(w.Runs()))
	}
	if got := Statuses(w.Runs()); strings.Join(got, ",") != "skipped (unapproved)" {
		t.Fatalf("expected the command to wait for the approval, got %v", got)
	}
}

func TestAnApprovedScriptNamedThroughALinkIsCopiedUnderItsNameInTheProject(t *testing.T) {
	for name, c := range map[string]struct{ link, target, declared, copied string }{
		"a link to the project, inside it": {"proj/current", ".", "proj/current/bin/check", "current/bin/check"},
		"a link to a directory, outside":   {"scripts", "proj/bin", "scripts/check", "bin/check"},
	} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			w.Write("bin/check", "echo v1\n")
			parent := filepath.Dir(w.ProjectDir)
			if err := os.Symlink(strings.Replace(c.target, "proj", w.ProjectDir, 1), filepath.Join(parent, c.link)); err != nil {
				t.Fatal(err)
			}
			w.SharedFile(checkJob("* * * * *", "Check.", "sh \"$AGS_APPROVED_DIR/"+c.copied+"\"") + "    approve_files: [" + filepath.Join(parent, c.declared) + "]\n")
			w.Register()
			w.CLI("run", "proj/check")
			if got := Statuses(w.Runs()); strings.Join(got, ",") != "succeeded" {
				t.Fatalf("expected the copy found at %s, got %v", c.copied, got)
			}
		})
	}
}

func TestACommandCanRunTheApprovedScriptWhateverTheCheckoutBecomes(t *testing.T) {
	w := New(t)
	w.Write("bin/report", "#!/bin/sh\necho v1\n")
	if err := os.Chmod(filepath.Join(w.ProjectDir, "bin/report"), 0o755); err != nil {
		t.Fatal(err)
	}
	w.SharedFile(checkJob("* * * * *", "Report.", "\"true\"") + "    command: pull-then-report\n    approve_files: [bin/report]\n")
	w.Register()
	w.CLI("run", "proj/check")
	run := w.Runs()[0]
	stdout, _ := os.ReadFile(filepath.Join(w.Paths.StateDir, "runs", "proj", "check", run.ID, "stdout"))
	if string(stdout) != "v1\n" {
		t.Fatalf("expected the approved script run, got %q and %v", stdout, Statuses(w.Runs()))
	}
}

func TestEvenATrailingNewlineOfADeclaredScriptNeedsApproval(t *testing.T) {
	w := New(t)
	w.Write("bin/check", "true\n")
	w.SharedFile(jobCallingAScript("[bin/check]"))
	w.Register()
	w.Write("bin/check", "true")
	if res := w.CLI("run", "proj/check"); res.Exit == 0 || !strings.Contains(res.Stderr, "not approved") {
		t.Fatalf("expected the run refused, got %d %s%s", res.Exit, res.Stdout, res.Stderr)
	}
}

func TestDeclaringAFileThatCannotBeReviewedIsAConfigError(t *testing.T) {
	for name, c := range map[string]struct{ declared, message string }{
		"outside the project": {"[../home/hosts.yml]", "outside the project"},
		"by a symbolic link":  {"[link]", "outside the project"},
		"by a parent":         {"[bin/../bin/check]", "name it without .."},
		"missing":             {"[bin/absent]", "file not found"},
		"a directory":         {"[bin]", "not a regular file"},
		"too long":            {"[bin/long]", "too long to review"},
		"not a list":          {"bin/check", "expected a list of files"},
	} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			target := filepath.Join(w.Home, "hosts.yml")
			w.Write(target, "token: "+secret+"\n")
			w.Write("bin/check", "true\n")
			w.Write("bin/long", strings.Repeat("true\n", 20000))
			if err := os.Symlink(target, filepath.Join(w.ProjectDir, "link")); err != nil {
				t.Fatal(err)
			}
			w.SharedFile(jobCallingAScript(c.declared))
			res := w.CLI("validate", w.ProjectDir)
			if out := res.Stdout + res.Stderr; res.Exit == 0 || !strings.Contains(out, c.message) || strings.Contains(out, secret) {
				t.Fatalf("expected %q, got %d %s", c.message, res.Exit, out)
			}
		})
	}
}

func TestTheLocalFileCannotDeclareFilesToApprove(t *testing.T) {
	w := New(t)
	w.Write("bin/check", "true\n")
	w.SharedFile(jobCallingAScript("[bin/check]"))
	w.LocalFile("jobs:\n  check:\n    approve_files: []\n")
	if res := w.CLI("validate", w.ProjectDir); res.Exit == 0 || !strings.Contains(res.Stdout+res.Stderr, "only goes in .ags.yml") {
		t.Fatalf("expected the local file refused, got %d %s%s", res.Exit, res.Stdout, res.Stderr)
	}
}
