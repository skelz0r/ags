package daemon_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
)

const waitingCommand = `default_command: waiting
commands:
  waiting:
    argv: ["sh", "-c", "echo $$ > child.pid; while [ ! -e go ]; do sleep 0.05; done"]
    stdin: none
    timeout: 20s
    report_within: never
notifications:
  channels: []
`

func startManualRun(t *testing.T, w *World, argv ...string) (*exec.Cmd, int) {
	t.Helper()
	w.Write(w.Paths.MachineConfig(), waitingCommand)
	w.SharedFile(weeklyAudit(""))
	w.Register()
	argv = append(argv, "run", "proj/audit")
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), "AGS_RUN_ID=")
	for key, value := range w.Env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() })
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		data, _ := os.ReadFile(filepath.Join(w.ProjectDir, "child.pid"))
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && strings.HasSuffix(string(data), "\n") {
			t.Cleanup(func() { syscall.Kill(-pid, syscall.SIGKILL) })
			return cmd, pid
		}
	}
	t.Fatal("the command never started")
	return nil, 0
}

func TestClosingTheTerminalDuringAManualRunStopsItsCommandAndEndsTheRun(t *testing.T) {
	w := New(t)
	cmd, child := startManualRun(t, w, builtAgs(t))
	cmd.Process.Signal(syscall.SIGHUP)
	cmd.Wait()

	if syscall.Kill(child, 0) == nil {
		t.Fatalf("the command %d survived the hangup", child)
	}
	if got := Statuses(w.Runs()); strings.Join(got, ",") != "failed (interrupted)" {
		t.Fatalf("expected the run to end interrupted, got %v", got)
	}
	w.Write("go", "")
	w.MustCLI("run", "proj/audit")
}

func TestAManualRunUnderNohupSurvivesClosingTheTerminal(t *testing.T) {
	w := New(t)
	cmd, _ := startManualRun(t, w, "nohup", builtAgs(t))
	cmd.Process.Signal(syscall.SIGHUP)
	w.Write("go", "")
	if err := cmd.Wait(); err != nil {
		t.Fatalf("expected the run to go on under nohup, got %v", err)
	}
	if got := Statuses(w.Runs()); strings.Join(got, ",") != "succeeded" {
		t.Fatalf("expected the run to succeed, got %v", got)
	}
}
