package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/skelz0r/ags/internal/config"
	"github.com/skelz0r/ags/internal/locale"
	"github.com/skelz0r/ags/internal/state"
)

const killGrace = 5 * time.Second

type Notifier interface {
	Notify(event, title, message string)
}

type Runner struct {
	Store    *state.Store
	Machine  *config.Machine
	Notifier Notifier
	Now      func() time.Time
}

type Request struct {
	Project      *config.Project
	Job          *config.Job
	Run          *state.Run
	SkipPrecheck bool
	Hold         bool
	Refresh      func() Standing
}

type Standing struct {
	Machine *config.Machine
	Project *config.Project
	Job     *config.Job
	Refusal string
}

func NewRun(p *config.Project, j *config.Job, trigger string, scheduledFor, decidedAt time.Time) *state.Run {
	return &state.Run{
		ID:            state.NewRunID(decidedAt),
		Project:       p.Name,
		Job:           j.Name,
		Trigger:       trigger,
		Status:        state.StatusRunning,
		ScheduledFor:  scheduledFor,
		LateBySeconds: int64(decidedAt.Sub(scheduledFor) / time.Second),
		StartedAt:     &decidedAt,
		Command:       j.CommandName,
		OwnerPID:      os.Getpid(),
		OwnerIdentity: state.ProcessIdentity(os.Getpid()),
	}
}

func (rn *Runner) Context(run *state.Run) config.RunContext {
	rc := config.RunContext{ID: run.ID, Trigger: run.Trigger, ScheduledFor: run.ScheduledFor, LateBy: run.LateBy(), JobStateDir: rn.Store.JobStateDir(run), StagedStateDir: rn.Store.StagedStateDir(run), ApprovedDir: rn.Store.ApprovedDir(run)}
	if rn.Store.Paths.Isolated {
		home, _ := filepath.Abs(filepath.Dir(rn.Store.Paths.StateDir))
		rc.AGSHome = ShellQuote(home)
	}
	if st, err := rn.Store.Read(); err == nil {
		rc.LastSuccessAt = st.LastSuccess[run.Key()]
	}
	return rc
}

func ShellQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n'\"$`\\|&;<>(){}*?[]#~") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (rn *Runner) Execute(ctx context.Context, req Request) *state.Run {
	run := req.Run
	if !rn.stillStands(&req) {
		return rn.finish(run)
	}
	p, j := req.Project, req.Job
	rc := rn.Context(run)
	switch file, changed, err := p.CopyApprovedFiles(j, rc.ApprovedDir); {
	case changed:
		run.Status, run.Reason = state.StatusSkipped, fmt.Sprintf("%s: %q changed since it was approved", state.ReasonUnapproved, file)
		return rn.finish(run)
	case err != nil:
		return rn.fail(run, "approved files: "+err.Error())
	}
	if err := os.MkdirAll(rc.JobStateDir, 0o700); err != nil {
		return rn.fail(run, "job state directory: "+err.Error())
	}
	if err := os.MkdirAll(rc.StagedStateDir, 0o700); err != nil {
		return rn.fail(run, "staged state directory: "+err.Error())
	}
	if j.Precheck == "" {
		rn.outageOver(run)
	}
	if j.Precheck != "" && !req.SkipPrecheck {
		output, ok := rn.precheck(ctx, p, j, run, rc)
		if !ok {
			return rn.finish(run)
		}
		rc.PrecheckOutput = output
		if !rn.stillStands(&req) {
			return rn.finish(run)
		}
		p, j = req.Project, req.Job
	}
	if req.Hold {
		run.Status, run.Reason = state.StatusSkipped, state.ReasonCircuit
		return rn.finish(run)
	}

	prompt := config.RenderPrompt(rn.Machine, p, j, rc)
	inv := config.Invoke(rn.Machine, p, j, rc, prompt)
	run.Argv = inv.Argv
	run.AwaitsReport = inv.Command.Reports()
	rn.Store.WriteRunFile(run, "prompt.md", []byte(prompt))
	rn.Store.SaveRun(run)

	stdout, err := os.OpenFile(filepath.Join(rn.Store.RunDir(run), "stdout"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return rn.fail(run, err.Error())
	}
	stderr, err := os.OpenFile(filepath.Join(rn.Store.RunDir(run), "stderr"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		stdout.Close()
		return rn.fail(run, err.Error())
	}
	cmd := exec.Command(inv.Argv[0], inv.Argv[1:]...)
	cmd.Dir = inv.Dir
	cmd.Env = withOwnBinary(locale.Ensure(append(os.Environ(), inv.Env...)))
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if inv.Command.Stdin == config.StdinPrompt {
		cmd.Stdin = strings.NewReader(inv.Stdin)
	}
	commandAt := rn.Now()
	run.CommandAt = &commandAt
	result := runProcess(ctx, cmd, inv.Command.Timeout, func() { rn.Store.CountHandoff(run, commandAt) })
	stdout.Close()
	stderr.Close()
	run.StderrTail = tail(filepath.Join(rn.Store.RunDir(run), "stderr"), tailBytes, tailLines)
	truncate(filepath.Join(rn.Store.RunDir(run), "stdout"))
	truncate(filepath.Join(rn.Store.RunDir(run), "stderr"))

	switch {
	case result.startErr != nil:
		return rn.fail(run, "start: "+result.startErr.Error())
	case result.interrupted:
		run.ExitCode = result.exitCode
		return rn.fail(run, state.ReasonInterrupted)
	case result.timedOut:
		run.ExitCode = result.exitCode
		return rn.fail(run, fmt.Sprintf("%s after %s", state.ReasonTimeout, inv.Command.Timeout))
	case result.exitCode != nil && *result.exitCode == 0:
		run.ExitCode = result.exitCode
		run.Status = state.StatusSucceeded
		run.StderrTail = ""
		rn.recordSuccess(run)
		return rn.finish(run)
	default:
		run.ExitCode = result.exitCode
		return rn.fail(run, describeExit(result.exitCode))
	}
}

func (rn *Runner) stillStands(req *Request) bool {
	if req.Refresh == nil {
		return true
	}
	now := req.Refresh()
	if now.Refusal != "" {
		req.Run.Status, req.Run.Reason = state.StatusSkipped, now.Refusal
		return false
	}
	rn.Machine, req.Project, req.Job = now.Machine, now.Project, now.Job
	req.Run.Command = now.Job.CommandName
	return true
}

func (rn *Runner) precheck(ctx context.Context, p *config.Project, j *config.Job, run *state.Run, rc config.RunContext) (string, bool) {
	output, ok := rn.runPrecheck(ctx, p, j, run, rc)
	if file, changed := p.ChangedSinceLoaded(j); changed {
		report := fmt.Sprintf("%q changed during the precheck, which may have run it unapproved", file)
		if ok || run.Status == state.StatusSkipped && strings.HasPrefix(run.Reason, state.ReasonPrecheck) {
			ok = false
			run.Status, run.Reason = state.StatusSkipped, state.ReasonUnapproved+": "+report
		} else {
			run.Warnings = append(run.Warnings, report)
		}
	}
	if run.Status == state.StatusPrecheckError {
		rn.notify(state.StatusPrecheckError, run, run.Reason)
	}
	return output, ok
}

func (rn *Runner) runPrecheck(ctx context.Context, p *config.Project, j *config.Job, run *state.Run, rc config.RunContext) (string, bool) {
	runDir := rn.Store.RunDir(run)
	logPath := filepath.Join(runDir, "precheck.log")
	warningsPath := filepath.Join(runDir, "precheck.warnings")
	stdoutPath, stderrPath := logPath+".stdout", logPath+".stderr"
	defer os.Remove(stdoutPath)
	defer os.Remove(stderrPath)
	defer os.Remove(warningsPath)
	var files [4]*os.File
	for i, path := range []string{logPath, stdoutPath, stderrPath, warningsPath} {
		flags := os.O_CREATE | os.O_TRUNC | os.O_WRONLY
		if path == logPath {
			flags |= os.O_APPEND
		}
		f, err := os.OpenFile(path, flags, 0o600)
		if err != nil {
			for _, opened := range files[:i] {
				opened.Close()
			}
			run.Status, run.Reason = state.StatusPrecheckError, err.Error()
			return "", false
		}
		files[i] = f
	}
	files[3].Close()
	log, stdout, stderr := files[0], files[1], files[2]
	timeout := j.EffectivePrecheckTimeout(rn.Machine)
	started := time.Now()
	cmd := exec.Command("/bin/sh", "-c", j.Precheck)
	cmd.Dir = p.Dir
	cmd.Env = append(os.Environ(), config.RunEnv(p, j, rc)...)
	cmd.Env = append(cmd.Env,
		"AGS_PRECHECK_DEADLINE="+strconv.FormatInt(started.Add(timeout).Unix(), 10),
		"AGS_PRECHECK_LOG="+logPath,
		"AGS_PRECHECK_WARNINGS="+warningsPath,
	)
	cmd.Env = withOwnBinary(locale.Ensure(cmd.Env))
	cmd.Stdout = multiFile{stdout, log}
	cmd.Stderr = stderr
	result := runProcess(ctx, cmd, timeout, nil)
	run.PrecheckSeconds = time.Since(started).Round(time.Millisecond).Seconds()
	stdout.Close()
	stderr.Close()
	run.Warnings = warningLines(warningsPath)
	wroteStderr := true
	if info, err := os.Stat(stderrPath); err == nil {
		wroteStderr = info.Size() > 0
	}
	logTail := precheckTail(logPath, stderrPath)
	errOut, _ := readHead(stderrPath, state.OutputLimit)
	if len(errOut) > 0 && !endsWithNewline(logPath) {
		log.Write([]byte("\n"))
	}
	log.Write(errOut)
	log.Close()
	out, readErr := readHead(stdoutPath, state.OutputLimit+1)
	truncate(logPath)
	if result.exitCode != nil && *result.exitCode == 0 && !result.timedOut && !result.interrupted {
		run.PrecheckFound = strings.TrimSpace(string(out)) != ""
	}

	if result.startErr == nil && !result.interrupted && (result.timedOut || *result.exitCode != ExitUnavailable) {
		rn.outageOver(run)
	}
	switch {
	case result.startErr != nil:
		run.Status, run.Reason = state.StatusPrecheckError, "start: "+result.startErr.Error()
	case result.interrupted:
		run.Status, run.Reason = state.StatusFailed, state.ReasonInterrupted
	case result.timedOut:
		run.Status, run.Reason = state.StatusPrecheckError, fmt.Sprintf("precheck timeout after %s", timeout)
	case *result.exitCode == 0 && !strings.Contains(j.Prompt, config.PrecheckOutputPlaceholder):
		return "", true
	case *result.exitCode == 0 && readErr != nil:
		run.Status, run.Reason = state.StatusPrecheckError, "precheck output: "+readErr.Error()
	case *result.exitCode == 0 && len(out) > state.OutputLimit:
		run.Status, run.Reason = state.StatusPrecheckError, fmt.Sprintf("precheck output over %d KiB, the limit of %s", state.OutputLimit/1024, config.PrecheckOutputPlaceholder)
	case *result.exitCode == 0:
		return strings.TrimRight(string(out), "\r\n"), true
	case *result.exitCode == ExitUnavailable:
		rn.unavailable(run, j, firstLine(string(out)), firstLine(string(errOut)))
	case *result.exitCode == 1 && !wroteStderr:
		run.Status = state.StatusSkipped
		run.Reason = state.ReasonPrecheck
		if detail := firstLines(string(out)); detail != "" {
			run.Reason += ": " + detail
		}
	default:
		run.Status, run.Reason = state.StatusPrecheckError, "precheck "+describeExit(result.exitCode)
		if complaint := firstLine(string(errOut)); complaint != "" {
			run.Reason += ": " + complaint
		}
	}
	run.ExitCode = result.exitCode
	if run.Status == state.StatusPrecheckError {
		run.PrecheckTail = logTail
	}
	return "", false
}

const ExitUnavailable = 75

func withOwnBinary(env []string) []string {
	exe, err := os.Executable()
	if err != nil || filepath.Base(exe) != "ags" {
		return env
	}
	path := ""
	for _, kv := range env {
		if value, ok := strings.CutPrefix(kv, "PATH="); ok {
			path = value
		}
	}
	return append(env, "PATH="+filepath.Dir(exe)+string(os.PathListSeparator)+path)
}

func (rn *Runner) unavailable(run *state.Run, j *config.Job, stdout, stderr string) {
	detail := stdout
	if detail == "" {
		detail = stderr
	}
	since := rn.Now()
	precheck := precheckFingerprint(j)
	err := rn.Store.Update(func(st *state.State) error {
		if outage, ok := st.Unavailable[run.Key()]; ok && outage.Precheck == precheck {
			since = outage.Since
		} else {
			st.Unavailable[run.Key()] = state.Outage{Since: since, Precheck: precheck}
		}
		return nil
	})
	if err != nil {
		run.Status, run.Reason = state.StatusPrecheckError, "precheck unavailable, outage start not saved: "+err.Error()
	} else if lasted := rn.Now().Sub(since); lasted >= j.OutageTolerance {
		run.Status = state.StatusPrecheckError
		run.Reason = fmt.Sprintf("precheck unavailable for %s", config.FormatDuration(lasted))
	} else {
		run.Status, run.Reason = state.StatusSkipped, state.ReasonUnavailable
	}
	if detail != "" {
		run.Reason += ": " + detail
	}
}

func precheckFingerprint(j *config.Job) string {
	sum := sha256.Sum256([]byte(j.Precheck))
	return hex.EncodeToString(sum[:6])
}

func (rn *Runner) outageOver(run *state.Run) {
	if st, err := rn.Store.Read(); err == nil {
		if _, ok := st.Unavailable[run.Key()]; !ok {
			return
		}
	}
	rn.Store.Update(func(st *state.State) error {
		delete(st.Unavailable, run.Key())
		return nil
	})
}

func readHead(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, limit))
}

func (rn *Runner) recordSuccess(run *state.Run) {
	rn.Store.Update(func(st *state.State) error {
		if run.StartedAt.After(st.LastSuccess[run.Key()]) {
			st.LastSuccess[run.Key()] = *run.StartedAt
		}
		return nil
	})
}

func (rn *Runner) fail(run *state.Run, reason string) *state.Run {
	run.Status, run.Reason = state.StatusFailed, reason
	rn.notify(state.StatusFailed, run, reason)
	return rn.finish(run)
}

func (rn *Runner) finish(run *state.Run) *state.Run {
	rn.settleStagedState(run)
	now := rn.Now()
	run.EndedAt = &now
	entry, _ := rn.Store.Record(run)
	return entry
}

func (rn *Runner) settleStagedState(run *state.Run) {
	staged := rn.Store.StagedStateDir(run)
	entries, err := os.ReadDir(staged)
	if err != nil {
		return
	}
	if len(entries) == 0 {
		os.Remove(staged)
		return
	}
	if run.Status != state.StatusSucceeded && run.Status != state.StatusSkipped || run.Unavailable() || run.Reason == state.ReasonCircuit || run.StoppedByOwner() {
		run.StagedState = state.StagedDiscarded
		return
	}
	jobDir := rn.Store.JobStateDir(run)
	for _, e := range entries {
		target := filepath.Join(jobDir, e.Name())
		if e.IsDir() {
			os.RemoveAll(target)
		}
		if err := os.Rename(filepath.Join(staged, e.Name()), target); err != nil {
			run.StagedState = state.StagedDiscarded
			run.Reason = "staged state not promoted: " + err.Error()
			return
		}
	}
	os.Remove(staged)
	run.StagedState = state.StagedPromoted
}

func (rn *Runner) notify(event string, run *state.Run, message string) {
	if rn.Notifier != nil {
		rn.Notifier.Notify(event, fmt.Sprintf("ags: %s/%s %s", run.Project, run.Job, event), message)
	}
}

type processResult struct {
	exitCode    *int
	timedOut    bool
	interrupted bool
	startErr    error
}

func runProcess(ctx context.Context, cmd *exec.Cmd, timeout time.Duration, started func()) processResult {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = killGrace
	if err := cmd.Start(); err != nil {
		return processResult{startErr: err}
	}
	if started != nil {
		started()
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var result processResult
	var err error
	select {
	case err = <-done:
	case <-timer.C:
		if exited(cmd) {
			err = <-done
			break
		}
		result.timedOut = true
		err = killGroup(cmd, done)
	case <-ctx.Done():
		result.interrupted = true
		err = killGroup(cmd, done)
	}
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if errors.Is(err, exec.ErrWaitDelay) {
		code = cmd.ProcessState.ExitCode()
	} else if err != nil {
		code = -1
	}
	result.exitCode = &code
	return result
}

func exited(cmd *exec.Cmd) bool {
	return errors.Is(cmd.Process.Signal(syscall.Signal(0)), os.ErrProcessDone)
}

func killGroup(cmd *exec.Cmd, done chan error) error {
	pgid := cmd.Process.Pid
	syscall.Kill(-pgid, syscall.SIGTERM)
	select {
	case err := <-done:
		syscall.Kill(-pgid, syscall.SIGKILL)
		return err
	case <-time.After(killGrace):
		syscall.Kill(-pgid, syscall.SIGKILL)
		return <-done
	}
}

func describeExit(code *int) string {
	if code == nil {
		return "no exit code"
	}
	if *code < 0 {
		return "killed by a signal"
	}
	return fmt.Sprintf("exit %d", *code)
}

func firstLines(s string) string {
	lines := strings.Split(strings.ToValidUTF8(s, "\uFFFD"), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(strings.Map(printable, line), " ")
	}
	return cut(strings.TrimSpace(strings.Join(lines, "\n")), 500)
}

func firstLine(s string) string {
	for _, line := range strings.Split(strings.ToValidUTF8(s, "\uFFFD"), "\n") {
		if line = strings.TrimSpace(strings.Map(printable, line)); line != "" {
			return cut(line, 200)
		}
	}
	return ""
}

func cut(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return strings.ToValidUTF8(s[:limit], "") + "…"
}

const (
	tailBytes         = 4096
	tailLines         = 12
	tailLineRunes     = 200
	precheckTailBytes = 2000
	precheckTailLines = 20
	warningsBytes     = state.OutputLimit
	warningsLines     = 20
)

func precheckTail(logPath, stderrPath string) string {
	lines := append(tailLinesOf(logPath, precheckTailBytes), tailLinesOf(stderrPath, precheckTailBytes)...)
	size := 0
	for i := len(lines) - 1; i >= 0; i-- {
		size += len(lines[i]) + 1
		if size-1 > precheckTailBytes || len(lines)-i > precheckTailLines {
			lines = lines[i+1:]
			break
		}
	}
	return strings.Join(lines, "\n")
}

func warningLines(path string) []string {
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return []string{"ags: the warnings file was removed or replaced, its warnings are lost"}
	}
	lines := tailLinesOf(path, warningsBytes)
	for i, line := range lines {
		lines[i] = strings.TrimSpace(line)
	}
	if len(lines) > warningsLines {
		lines = lines[len(lines)-warningsLines:]
	}
	return lines
}

func tail(path string, maxBytes int64, maxLines int) string {
	kept := tailLinesOf(path, maxBytes)
	if len(kept) > maxLines {
		kept = kept[len(kept)-maxLines:]
	}
	return strings.Join(kept, "\n")
}

func tailLinesOf(path string, maxBytes int64) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil
	}
	offset := max(0, info.Size()-maxBytes)
	buf := make([]byte, info.Size()-offset)
	n, _ := f.ReadAt(buf, offset)
	text := strings.TrimRight(strings.ToValidUTF8(string(buf[:n]), ""), "\n")
	lines := strings.Split(text, "\n")
	if offset > 0 && len(lines) > 1 {
		lines = lines[1:]
	}
	var kept []string
	for _, line := range lines {
		line = strings.TrimRight(strings.Map(printable, line), " ")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if runes := []rune(line); len(runes) > tailLineRunes {
			line = string(runes[:tailLineRunes]) + "…"
		}
		kept = append(kept, line)
	}
	return kept
}

func printable(r rune) rune {
	switch {
	case r == '\t':
		return ' '
	case r < 0x20, r == 0x7f, r >= 0x80 && r < 0xa0:
		return -1
	}
	return r
}

func truncate(path string) {
	if info, err := os.Stat(path); err == nil && info.Size() > state.OutputLimit {
		os.Truncate(path, state.OutputLimit)
	}
}

type multiFile []*os.File

func (m multiFile) Write(b []byte) (int, error) {
	for _, f := range m {
		if _, err := f.Write(b); err != nil {
			return 0, err
		}
	}
	return len(b), nil
}

func endsWithNewline(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return true
	}
	defer f.Close()
	last := make([]byte, 1)
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return true
	}
	_, err = f.ReadAt(last, info.Size()-1)
	return err != nil || last[0] == '\n'
}
