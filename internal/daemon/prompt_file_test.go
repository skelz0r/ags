package daemon_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
)

const secret = "FAKE-TOKEN-123"

func TestASharedFileCannotNameAPromptOutsideTheProject(t *testing.T) {
	ways := map[string]func(t *testing.T, w *World, target string) string{
		"by a parent directory": func(*testing.T, *World, string) string { return "../home/hosts.yml" },
		"by an absolute path":   func(_ *testing.T, _ *World, target string) string { return target },
		"by a symbolic link": func(t *testing.T, w *World, target string) string {
			if err := os.Symlink(target, filepath.Join(w.ProjectDir, "prompt.md")); err != nil {
				t.Fatal(err)
			}
			return "prompt.md"
		},
		"by a linked directory": func(t *testing.T, w *World, target string) string {
			if err := os.Symlink(filepath.Dir(target), filepath.Join(w.ProjectDir, "prompts")); err != nil {
				t.Fatal(err)
			}
			return "prompts/hosts.yml"
		},
	}
	files := map[string]func(path string) string{
		"prompt_file": func(path string) string {
			return strings.Replace(everyMinute, "prompt: Check.", "prompt_file: "+path, 1)
		},
		"preprompt_file": func(path string) string { return everyMinute + "preprompt_file: " + path + "\n" },
	}
	for way, arrange := range ways {
		for key, shared := range files {
			t.Run(key+" "+way, func(t *testing.T) {
				w := New(t)
				w.EnableNavette()
				w.SharedFile(everyMinute)
				w.Register()
				target := filepath.Join(w.Home, "hosts.yml")
				w.Write(target, "token: "+secret+"\n")
				w.SharedFile(shared(arrange(t, w, target)))
				d := w.Daemon()
				w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 1, 0), 30*time.Second)

				for _, p := range w.NavettePosts() {
					if strings.Contains(strings.Join(p.Args, " "), secret) {
						t.Fatalf("the file reached the inbox: %v", p.Args)
					}
				}
				if len(w.NavettePostsFor("ags:proj:@config")) == 0 {
					t.Fatal("expected the refusal itself posted")
				}
				if len(w.NavettePostsFor("ags:proj:check@approval")) != 0 {
					t.Fatal("expected no approval asked for a refused file")
				}
				for _, args := range [][]string{{"validate", w.ProjectDir}, {"approve", "proj"}} {
					res := w.CLI(args...)
					if out := res.Stdout + res.Stderr; res.Exit == 0 || !strings.Contains(out, "outside the project") || strings.Contains(out, secret) {
						t.Fatalf("expected ags %v to refuse the file without showing it, got %d %s", args, res.Exit, out)
					}
				}
			})
		}
	}
}

func TestALocalPromptDoesNotHideASharedOneOutsideTheProject(t *testing.T) {
	w := New(t)
	w.Write(filepath.Join(w.Home, "hosts.yml"), "token: "+secret+"\n")
	w.SharedFile(strings.Replace(everyMinute, "prompt: Check.", "prompt_file: ../home/hosts.yml", 1))
	w.LocalFile("jobs:\n  check:\n    prompt: Mine.\n")
	res := w.CLI("add", w.ProjectDir, "--name", "proj")
	if out := res.Stdout + res.Stderr; res.Exit == 0 || !strings.Contains(out, "outside the project") || strings.Contains(out, secret) {
		t.Fatalf("expected the shared file refused, got %d %s", res.Exit, out)
	}
}

func TestAPromptLinkedInsideTheProjectOrNamedByTheLocalFileIsAccepted(t *testing.T) {
	w := New(t)
	w.Write("docs/check.md", "Check.\n")
	if err := os.Symlink("docs/check.md", filepath.Join(w.ProjectDir, "check.md")); err != nil {
		t.Fatal(err)
	}
	w.SharedFile(strings.Replace(everyMinute, "prompt: Check.", "prompt_file: check.md", 1))
	w.Write(filepath.Join(w.Home, "mine.md"), "Mine.\n")
	w.LocalFile("jobs:\n  mine:\n    schedule: \"* * * * *\"\n    prompt_file: ../home/mine.md\n")
	w.Register()
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)
	if got := Statuses(w.Runs()); strings.Join(got, ",") != "succeeded,succeeded" {
		t.Fatalf("expected both jobs to run, got %v", got)
	}
}

func TestAPromptStartingWithADashNeverReadsAsAnOptionOfItsCommand(t *testing.T) {
	w := New(t)
	w.Write(w.Paths.MachineConfig(), strings.Replace(MachineConfig, "preprompt: Machine preprompt.\n", "", 1))
	w.SharedFile(`version: 1
jobs:
  triage:
    schedule: "0 9 * * *"
    command: prompt-arg
    precheck: echo "--model=other title of an issue"
    prompt: "{precheck.output}"
`)
	w.Register()
	w.MustCLI("run", "proj/triage")
	argv, _ := w.Show(w.Runs()[0].ID)["argv"].([]any)
	if last := argv[len(argv)-1].(string); !strings.HasPrefix(last, "\n--model=other title") {
		t.Fatalf("expected the prompt kept whole but not starting with a dash, got %q", last)
	}
}
