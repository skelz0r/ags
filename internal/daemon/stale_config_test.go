package daemon_test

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

const checkWithFailing = everyMinute + "    command: failing\n"

func breakSharedFile(w *World, content string) {
	w.SharedFile(content + "    shedule: typo\n")
}

func firstRunThen(t *testing.T, shared string, change func(w *World)) []Run {
	t.Helper()
	w := New(t)
	w.SharedFile(shared)
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)
	if len(w.Runs()) != 1 {
		t.Fatalf("expected one run before the change, got %v", Statuses(w.Runs()))
	}
	w.Now = At(19, 10, 0, 10)
	change(w)
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 1, 0), 30*time.Second)
	return w.Runs()
}

func expectStatuses(t *testing.T, runs []Run, expected string) {
	t.Helper()
	if got := strings.Join(Statuses(runs), ","); got != expected {
		t.Fatalf("expected %s, got %s", expected, got)
	}
}

func expectNeverStarted(t *testing.T, r Run) {
	t.Helper()
	if r.Status != "skipped" || r.Trigger != "" {
		t.Fatalf("expected an occurrence skipped by the tick, not a run stopped before it started, got %+v", r)
	}
}

func replaceInMachine(w *World, old, replacement string) {
	w.T.Helper()
	if !strings.Contains(MachineConfig, old) {
		w.T.Fatalf("%q is not in the machine config", old)
	}
	w.Write(w.Paths.MachineConfig(), strings.Replace(MachineConfig, old, replacement, 1))
}

func TestACommandRemovedFromTheMachineConfigRunsNoMore(t *testing.T) {
	runs := firstRunThen(t, checkWithFailing, func(w *World) {
		replaceInMachine(w, "  failing:\n", "  renamed:\n")
	})
	expectStatuses(t, runs, "failed (exit 3),skipped (unknown command)")
}

func TestACommandChangedInTheMachineConfigAppliesToAProjectKeptWhileInvalid(t *testing.T) {
	runs := firstRunThen(t, checkWithFailing, func(w *World) {
		breakSharedFile(w, checkWithFailing)
		replaceInMachine(w, "exit 3", "exit 4")
	})
	expectStatuses(t, runs, "failed (exit 3),failed (exit 4)")
}

func TestADefaultCommandReplacedInTheMachineConfigAppliesToAProjectKeptWhileInvalid(t *testing.T) {
	runs := firstRunThen(t, everyMinute, func(w *World) {
		breakSharedFile(w, everyMinute)
		replaceInMachine(w, "default_command: record", "default_command: failing")
	})
	expectStatuses(t, runs, "succeeded,failed (exit 3)")
}

func TestAPauseStopsAJobKeptWhileItsProjectIsInvalid(t *testing.T) {
	for name, pause := range map[string]func(w *World){
		"written by hand in the local file": func(w *World) {
			w.LocalFile("jobs:\n  check:\n    enabled: false\n")
		},
		"written by hand in the shared file": func(w *World) {
			breakSharedFile(w, everyMinute+"    enabled: false\n")
		},
		"ags pause of the job": func(w *World) {
			w.MustCLI("pause", "proj/check")
		},
		"ags pause of the project": func(w *World) {
			w.MustCLI("pause", "proj")
		},
	} {
		t.Run(name, func(t *testing.T) {
			runs := firstRunThen(t, everyMinute, func(w *World) {
				breakSharedFile(w, everyMinute)
				pause(w)
			})
			expectStatuses(t, runs, "succeeded,skipped (paused)")
			expectNeverStarted(t, runs[0])
		})
	}
}

func TestWhatWasWithdrawnFromAKeptProjectOnlyComesBackOnceItIsValid(t *testing.T) {
	other := "  other:\n    schedule: \"0 3 * * *\"\n    prompt: Other.\n    command: unknown\n"
	for name, c := range map[string]struct {
		edits     []string
		meanwhile string
	}{
		"a paused job enabled again":           {[]string{everyMinute + "    enabled: false\n    shedule: typo\n", everyMinute + "    enabled: true\n    shedule: typo\n"}, "succeeded,skipped (paused) x2"},
		"a deleted job with a typo in another": {[]string{"version: 1\ntimezone: Europe/Paris\njobs:\n" + other, "version: 1\ntimezone: Europe/Paris\njobs:\n" + other + "    shedule: typo\n"}, "succeeded"},
	} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			w.SharedFile(everyMinute)
			w.Register()
			d := w.Daemon()
			w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)
			for i, edit := range c.edits {
				w.SharedFile(edit)
				w.TickEvery(d, At(19, 10, i, 30), At(19, 10, i+1, 0), 30*time.Second)
			}
			expectStatuses(t, w.Runs(), c.meanwhile)

			w.SharedFile(everyMinute)
			w.TickEvery(d, At(19, 10, 2, 30), At(19, 10, 3, 0), 30*time.Second)
			if last := w.Runs()[0]; last.Status != "succeeded" || !last.ScheduledFor.Equal(At(19, 10, 3, 0)) {
				t.Fatalf("expected the job back once the project is valid, got %+v", last)
			}
		})
	}
}

func TestALocalFileBroughtByAPullDoesNotUndoThePauseOfTheSharedFile(t *testing.T) {
	runs := firstRunThen(t, everyMinute, func(w *World) {
		w.LocalFile("jobs:\n  check:\n    enabled: true\n")
		git(w.T, w.ProjectDir, "add", "-f", ".ags.local.yml")
		w.SharedFile(everyMinute + "    enabled: false\n")
	})
	expectStatuses(t, runs, "succeeded,skipped (paused)")
}

func TestAJobEnabledOnlyByTheLocalFileKeepsRunningWhileTheProjectIsInvalid(t *testing.T) {
	for name, breakLocal := range map[string]string{
		"shared file broken":    "jobs:\n  check:\n    enabled: TRUE\n",
		"local file unreadable": "jobs: [\n",
	} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			shared := everyMinute + "    enabled: false\n"
			w.SharedFile(shared)
			w.LocalFile("jobs:\n  check:\n    enabled: true\n")
			w.Register()
			d := w.Daemon()
			w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)
			breakSharedFile(w, shared)
			w.LocalFile(breakLocal)
			w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 1, 0), 30*time.Second)
			expectStatuses(t, w.Runs(), "succeeded,succeeded")
		})
	}
}

func TestAJobAbsentWhileTheRegistryIsUnreadableIsCaughtUpOnceBothAreBack(t *testing.T) {
	w := New(t)
	w.SharedFile(dailyAudit)
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 8, 50, 0))
	registry, err := os.ReadFile(w.Paths.Registry())
	if err != nil {
		t.Fatal(err)
	}
	w.Write(w.Paths.Registry(), "projects: [\n")
	w.SharedFile("version: 1\njobs: {}\n")
	w.TickEvery(d, At(19, 8, 59, 30), At(19, 9, 1, 0), 30*time.Second)
	w.Write(w.Paths.Registry(), string(registry))
	w.SharedFile(dailyAudit)
	w.TickEvery(d, At(19, 9, 5, 0), At(19, 9, 7, 0), 30*time.Second)
	expectStatuses(t, w.Runs(), "succeeded")
}

func TestAProjectRegisteredTwiceUnderOneNameStillRuns(t *testing.T) {
	w := New(t)
	w.SharedFile(everyMinute)
	w.Register()
	other := filepath.Join(w.Root, "other")
	w.Write(filepath.Join(other, ".ags.yml"), "version: 1\njobs: {}\n")
	resolved, err := filepath.EvalSymlinks(w.ProjectDir)
	if err != nil {
		t.Fatal(err)
	}
	w.Write(w.Paths.Registry(), fmt.Sprintf("projects:\n  - {name: proj, path: %s}\n  - {name: proj, path: %s}\n", other, resolved))
	w.TickEvery(w.Daemon(), At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)
	expectStatuses(t, w.Runs(), "succeeded")
}

func TestAJobPausedInOneOfTwoEntriesOfTheSameNameIsPaused(t *testing.T) {
	runs := firstRunThen(t, everyMinute, func(w *World) {
		w.LocalFile("jobs:\n  check:\n    enabled: true\n  check:\n    enabled: false\n")
	})
	expectStatuses(t, runs, "succeeded,skipped (paused)")
}

func TestAPauseSaidTwiceDifferentlyInOneJobIsAPause(t *testing.T) {
	for _, fields := range []string{"enabled: false\n    enabled: true", "enabled: true\n    enabled: false"} {
		runs := firstRunThen(t, everyMinute, func(w *World) {
			w.LocalFile("jobs:\n  check:\n    " + fields + "\n")
		})
		expectStatuses(t, runs, "succeeded,skipped (paused)")
	}
}

func TestASharedJobOfTheSameNameDoesNotPauseALocalJob(t *testing.T) {
	w := New(t)
	w.LocalFile("jobs:\n  check:\n    schedule: \"* * * * *\"\n    prompt: Mine.\n    enabled: true\n")
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)
	breakSharedFile(w, everyMinute+"    enabled: false\n")
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 1, 0), 30*time.Second)
	expectStatuses(t, w.Runs(), "succeeded,succeeded")
}

func TestAgsPauseOfAProjectCoversAJobStillKeptThoughGoneFromABrokenFile(t *testing.T) {
	runs := firstRunThen(t, everyMinute, func(w *World) {
		w.SharedFile("version: 1\ntimezone: Europe/Paris\njobs:\n  other:\n    schedule: \"0 3 * * *\"\n    prompt: Other.\n    shedule: typo\n")
		w.MustCLI("pause", "proj")
	})
	expectStatuses(t, runs, "succeeded,skipped (paused)")
}

func TestAnUnfinishedEditOfALocalJobKeepsItInService(t *testing.T) {
	w := New(t)
	w.LocalFile("jobs:\n  mine:\n    schedule: \"* * * * *\"\n    prompt: Mine.\n")
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)
	w.LocalFile("jobs:\n  mine:\n    prompt: Mine.\n")
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 1, 0), 30*time.Second)
	expectStatuses(t, w.Runs(), "succeeded,succeeded")
}

func TestADefaultCommandRenamedWhileTheRegistryIsUnreadableStillRuns(t *testing.T) {
	runs := firstRunThen(t, everyMinute, func(w *World) {
		w.Write(w.Paths.Registry(), "projects: [\n")
		w.Write(w.Paths.MachineConfig(), strings.NewReplacer("default_command: record", "default_command: renamed", "  record:\n", "  renamed:\n").Replace(MachineConfig))
	})
	expectStatuses(t, runs, "succeeded,succeeded")
}

func TestACommandWithdrawnFromAProjectAlreadyInvalidIsNotified(t *testing.T) {
	w := New(t)
	w.SharedFile(checkWithFailing)
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 9, 59, 0))
	breakSharedFile(w, checkWithFailing)
	w.Tick(d, At(19, 9, 59, 10))
	replaceInMachine(w, "  failing:\n", "  renamed:\n")
	w.Tick(d, At(19, 9, 59, 20))
	d.Wait()
	if notes := invalidNotes(w); len(notes) != 2 || !strings.Contains(notes[1], "unknown command \"failing\"") {
		t.Fatalf("expected the withdrawn command notified on top of the first error, got %q", notes)
	}
}

func TestAgsPauseWritesNothingWhenItCannotPauseSafely(t *testing.T) {
	const incomplete = "jobs:\n  - check\n"
	for name, c := range map[string]struct {
		target, local string
		prepare       func(w *World)
	}{
		"a job the daemon does not know":      {"proj/other", "", func(*World) {}},
		"a local file with errors of its own": {"proj/check", incomplete, func(w *World) { w.LocalFile(incomplete) }},
		"a local file deleted but still tracked by git": {"proj/check", "", func(w *World) {
			w.LocalFile("jobs: {}\n")
			git(w.T, w.ProjectDir, "add", "-f", ".ags.local.yml")
			if err := os.Remove(filepath.Join(w.ProjectDir, ".ags.local.yml")); err != nil {
				w.T.Fatal(err)
			}
		}},
		"a local file tracked by git": {"proj/check", "jobs: {}\n", func(w *World) {
			w.LocalFile("jobs: {}\n")
			git(w.T, w.ProjectDir, "add", "-f", ".ags.local.yml")
		}},
		"a job deleted from the shared file": {"proj/check", "", func(w *World) {
			w.SharedFile("version: 1\njobs:\n  other:\n    schedule: \"0 3 * * *\"\n    prompt: Other.\n    command: unknown\n")
		}},
		"a project directory that is gone": {"proj", "", func(w *World) {
			if err := os.RemoveAll(w.ProjectDir); err != nil {
				w.T.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			firstRunThen(t, everyMinute, func(w *World) {
				breakSharedFile(w, everyMinute)
				c.prepare(w)
				if res := w.CLI("pause", c.target); res.Exit != 2 {
					t.Fatalf("expected the invalid config reported, got %d %s%s", res.Exit, res.Stdout, res.Stderr)
				}
				if local, _ := os.ReadFile(filepath.Join(w.ProjectDir, ".ags.local.yml")); string(local) != c.local {
					t.Fatalf("expected the local file untouched, got %q", local)
				}
			})
		})
	}
}

func TestAgsPauseSaysInJSONThatTheConfigIsStillInvalid(t *testing.T) {
	firstRunThen(t, everyMinute, func(w *World) {
		breakSharedFile(w, everyMinute)
		var data struct {
			Paused  []string `json:"paused"`
			Invalid string   `json:"invalid"`
		}
		w.MustCLI("pause", "proj", "--json").Decode(t, &data)
		if strings.Join(data.Paused, ",") != "proj/check" || !strings.Contains(data.Invalid, "shedule") {
			t.Fatalf("expected the paused job and the errors, got %+v", data)
		}
	})
}

func TestAJobDeletedFromAFileThatReadsRunsNoMoreWhileAnotherJobIsInvalid(t *testing.T) {
	runs := firstRunThen(t, everyMinute+"  other:\n    schedule: \"0 3 * * *\"\n    prompt: Other.\n", func(w *World) {
		w.SharedFile("version: 1\ntimezone: Europe/Paris\njobs:\n  other:\n    schedule: \"0 3 * * *\"\n    prompt: Other.\n    command: unknown\n")
	})
	expectStatuses(t, runs, "succeeded")
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if present(path) {
			return
		}
	}
	t.Fatalf("%s never appeared", path)
}

var withdrawals = map[string]struct {
	withdraw func(w *World)
	status   string
}{
	"its project removed": {func(w *World) {
		if res := w.MustCLI("remove", "proj"); !strings.Contains(res.Stdout, "in progress") {
			w.T.Fatalf("expected ags remove to name the run in progress, got %q", res.Stdout)
		}
	}, "skipped (withdrawn)"},
	"its job deleted": {func(w *World) { w.MustCLI("delete", "proj/check", "--yes") }, "skipped (withdrawn)"},
	"its job paused":  {func(w *World) { w.MustCLI("pause", "proj/check") }, "skipped (paused)"},
	"its command removed": {func(w *World) {
		replaceInMachine(w, "  failing:\n", "  renamed:\n")
	}, "skipped (unknown command)"},
}

func TestARunInItsPrecheckHandsNothingOffOnce(t *testing.T) {
	for name, c := range withdrawals {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			started, release := filepath.Join(w.Root, "started"), filepath.Join(w.Root, "release")
			w.SharedFile(checkWithFailing + fmt.Sprintf("    precheck_timeout: 9s\n    precheck: echo seen > \"$AGS_STAGED_STATE_DIR/seen\"; touch '%s'; while [ ! -e '%s' ]; do sleep 0.05; done\n", started, release))
			w.Register()
			d := w.Daemon()
			w.Tick(d, At(19, 9, 59, 30))
			w.Tick(d, At(19, 10, 0, 0))
			waitForFile(t, started)
			c.withdraw(w)
			w.Write(release, "")
			d.Wait()

			expectStatuses(t, w.Runs(), c.status)
			if present(filepath.Join(w.Paths.JobsDir(), "proj", "check", "seen")) {
				t.Fatal("the items of a run that handed nothing off were recorded as seen")
			}
		})
	}
}

func TestARunInItsPrecheckObeysAWithdrawalTheDaemonSawBeforeAFileBroke(t *testing.T) {
	for name, c := range map[string]struct {
		withdraw, breakFile func(w *World)
		status              string
	}{
		"project removed, registry unreadable": {
			func(w *World) { w.MustCLI("remove", "proj") },
			func(w *World) { w.Write(w.Paths.Registry(), "projects: [\n") }, "skipped (withdrawn)"},
		"job paused, local file unreadable": {
			func(w *World) { w.MustCLI("pause", "proj/check") },
			func(w *World) { w.LocalFile("jobs: [\n") }, "skipped (paused)"},
	} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			started, release := filepath.Join(w.Root, "started"), filepath.Join(w.Root, "release")
			w.SharedFile(everyMinute + fmt.Sprintf("    precheck_timeout: 9s\n    precheck: touch '%s'; while [ ! -e '%s' ]; do sleep 0.05; done\n", started, release))
			w.Register()
			d := w.Daemon()
			w.Tick(d, At(19, 9, 59, 30))
			w.Tick(d, At(19, 10, 0, 0))
			waitForFile(t, started)
			c.withdraw(w)
			w.Tick(d, At(19, 10, 0, 10))
			c.breakFile(w)
			w.Tick(d, At(19, 10, 0, 20))
			w.Write(release, "")
			d.Wait()
			expectStatuses(t, w.Runs(), c.status)
		})
	}
}

func TestARunWaitingForASlotStartsNothingOnce(t *testing.T) {
	for name, c := range withdrawals {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			marker := filepath.Join(w.Root, "prechecked")
			release := filepath.Join(w.Root, "release")
			busy := filepath.Join(w.Root, "busy")
			shared := "version: 1\ntimezone: Europe/Paris\njobs:\n"
			for i := range 4 {
				shared += fmt.Sprintf("  busy-%d:\n    schedule: \"0 10 * * *\"\n    prompt: Busy.\n    precheck_timeout: 9s\n    precheck: touch '%s-%d'; while [ ! -e '%s' ]; do sleep 0.05; done; exit 1\n", i, busy, i, release)
			}
			shared += fmt.Sprintf("  check:\n    schedule: \"1 10 * * *\"\n    prompt: Check.\n    command: failing\n    precheck: touch '%s'\n", marker)
			w.SharedFile(shared)
			w.Register()
			d := w.Daemon()
			w.Tick(d, At(19, 9, 59, 30))
			w.Tick(d, At(19, 10, 0, 0))
			for i := range 4 {
				waitForFile(t, fmt.Sprintf("%s-%d", busy, i))
			}
			w.Tick(d, At(19, 10, 0, 30))
			w.Tick(d, At(19, 10, 1, 0))
			c.withdraw(w)
			w.Write(release, "")
			d.Wait()

			expectStatuses(t, w.Runs("--job", "check"), c.status)
			if present(marker) {
				t.Fatal("the precheck ran")
			}
		})
	}
}

func TestAJobPausedWhileItsProjectIsBeingLoadedRunsNoMore(t *testing.T) {
	w := New(t)
	w.SharedFile(everyMinute)
	w.LocalFile("jobs: {}\n")
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)

	paused := filepath.Join(w.Root, "paused.yml")
	w.Write(paused, everyMinute+"    enabled: false\n")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(w.Root, "slow-git")
	w.Write(filepath.Join(bin, "git"), fmt.Sprintf("#!/bin/sh\nif [ -e '%[1]s' ]; then mv '%[1]s' '%[2]s'; fi\nexec '%[3]s' \"$@\"\n", paused, filepath.Join(w.ProjectDir, ".ags.yml"), git))
	if err := os.Chmod(filepath.Join(bin, "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	w.LocalFile("timezone: Europe/Paris\n")
	w.TickEvery(d, At(19, 10, 0, 30), At(19, 10, 2, 0), 30*time.Second)

	if present(paused) {
		t.Fatal("the pause was not written during the load")
	}
	expectStatuses(t, w.Runs(), "succeeded,skipped (paused) x2")
	expectNeverStarted(t, w.Runs()[0])
}
