package agstest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skelz0r/ags/internal/cli"
	"github.com/skelz0r/ags/internal/daemon"
	"github.com/skelz0r/ags/internal/notify"
	"github.com/skelz0r/ags/internal/pane"
	"github.com/skelz0r/ags/internal/paths"
)

const MachineConfig = `default_command: record
preprompt: Machine preprompt.
precheck_timeout: 1s
commands:
  record:
    argv: ["sh", "-c", "cat; echo done"]
    timeout: 10s
    report_within: never
  agent:
    argv: ["sh", "-c", "cat > /dev/null; echo handed-off"]
    timeout: 10s
  pull-then-report:
    argv: ["sh", "-c", "cat > /dev/null; echo echo v2 > bin/report; \"$AGS_APPROVED_DIR/bin/report\""]
    timeout: 10s
    report_within: never
  waiting-agent:
    argv: ["sh", "-c", "cat > /dev/null; while [ ! -e \"$AGS_JOB_STATE_DIR/go\" ]; do sleep 0.05; done"]
    timeout: 10s
  slow:
    argv: ["sleep", "30"]
    stdin: none
    timeout: 1m
  short-timeout:
    argv: ["sleep", "30"]
    stdin: none
    timeout: 1s
  stubborn:
    argv: ["sh", "-c", "(trap '' TERM; exec sh -c 'echo $$ > child.pid; exec sleep 30') & wait"]
    stdin: none
    timeout: 1s
  failing:
    argv: ["sh", "-c", "echo broken >&2; exit 3"]
  dispatch:
    argv: ["sh", "-c", "cat > /dev/null; if [ -e fail ]; then echo 'dispatch: enqueue' >&2; echo 'unreadable tab 1 of herdr workspace wW' >&2; exit 1; fi; echo handed-off"]
  prompt-arg:
    argv: ["sh", "-c", "printf '%s' \"$1\"", "sh", "{prompt}"]
    prompt_arg: true
    report_within: never
  path-and-prompt:
    argv: ["sh", "-c", "printf '%s' \"$1\"", "sh", "{project.path}|{prompt}"]
    prompt_arg: true
    report_within: never
  last-success:
    argv: ["sh", "-c", "echo \"$AGS_LAST_SUCCESS_AT\"; test ! -e fail"]
    stdin: none
  memory:
    argv: ["sh", "-c", "cat \"$AGS_JOB_STATE_DIR/seen\""]
    stdin: none
notifications:
  on: [failed, missed, precheck_error, invalid, unapproved]
  channels: [desktop]
`

var Paris = mustLoad("Europe/Paris")

func mustLoad(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

type Notification struct {
	Event, Title, Message string
}

type Recorder struct {
	mu    sync.Mutex
	Notes []Notification
}

func (r *Recorder) Notify(event, title, message string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Notes = append(r.Notes, Notification{event, title, message})
}

func (r *Recorder) Block() (release func()) {
	r.mu.Lock()
	return r.mu.Unlock
}

func (r *Recorder) Count(event string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, note := range r.Notes {
		if note.Event == event {
			n++
		}
	}
	return n
}

type World struct {
	T          *testing.T
	Root       string
	Home       string
	ProjectDir string
	Paths      paths.Paths
	Now        time.Time
	Width      int
	Notes      *Recorder
	Env        map[string]string
	daemons    []*daemon.Daemon
}

func New(t *testing.T) *World {
	t.Helper()
	root := t.TempDir()
	w := &World{
		T:          t,
		Root:       root,
		Home:       filepath.Join(root, "home"),
		ProjectDir: filepath.Join(root, "proj"),
		Notes:      &Recorder{},
		Now:        time.Date(2026, 10, 19, 8, 0, 0, 0, Paris),
	}
	w.Env = map[string]string{"AGS_HOME": filepath.Join(root, "ags"), "HOME": w.Home, "PATH": filepath.Join(root, "bin") + string(os.PathListSeparator) + os.Getenv("PATH")}
	w.Write(filepath.Join(root, "bin", "navette"), fakeNavette(root))
	os.Chmod(filepath.Join(root, "bin", "navette"), 0o755)
	w.Write(filepath.Join(root, "bin", "herdr"), fakeHerdr(filepath.Join(root, "herdr")))
	os.Chmod(filepath.Join(root, "bin", "herdr"), 0o755)
	os.MkdirAll(filepath.Join(root, "herdr", "panes"), 0o755)
	w.Paths = paths.Resolve(w.getenv)
	for _, dir := range []string{w.Home, w.ProjectDir, w.Paths.ConfigDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	w.Write(w.Paths.MachineConfig(), MachineConfig)
	git := exec.Command("git", "init", "-q", w.ProjectDir)
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	w.Write(filepath.Join(w.ProjectDir, ".gitignore"), ".ags.local.yml\n")
	t.Cleanup(func() {
		for _, d := range w.daemons {
			d.Stop()
		}
	})
	return w
}

func (w *World) getenv(key string) string { return w.Env[key] }

func (w *World) Write(path, content string) {
	w.T.Helper()
	if !filepath.IsAbs(path) {
		path = filepath.Join(w.ProjectDir, path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		w.T.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		w.T.Fatal(err)
	}
}

func (w *World) SharedFile(content string) {
	w.Write(".ags.yml", content)
}

func (w *World) LocalFile(content string) {
	w.Write(".ags.local.yml", content)
}

type Result struct {
	Exit   int
	Stdout string
	Stderr string
	OK     bool            `json:"ok"`
	Data   json.RawMessage `json:"data"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (r Result) Decode(t *testing.T, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Data, v); err != nil {
		t.Fatalf("decode %s: %v", r.Data, err)
	}
}

func (w *World) CLI(args ...string) Result {
	w.T.Helper()
	return w.run(strings.NewReader(""), false, args)
}

func (w *World) CLIAnswering(answer string, args ...string) Result {
	w.T.Helper()
	return w.run(strings.NewReader(answer+"\n"), true, args)
}

type readerAfter struct {
	io.Reader
	before func()
}

func (r *readerAfter) Read(p []byte) (int, error) {
	if r.before != nil {
		r.before()
		r.before = nil
	}
	return r.Reader.Read(p)
}

func (w *World) CLIAnsweringAfter(before func(), answer string, args ...string) Result {
	w.T.Helper()
	return w.run(&readerAfter{Reader: strings.NewReader(answer + "\n"), before: before}, true, args)
}

func (w *World) run(input io.Reader, tty bool, args []string) Result {
	w.T.Helper()
	var stdout, stderr bytes.Buffer
	app := &cli.App{
		Getenv:   w.getenv,
		Stdin:    input,
		IsTTY:    tty,
		Width:    func() int { return w.Width },
		Stdout:   &stdout,
		Stderr:   &stderr,
		Now:      func() time.Time { return w.Now },
		Notifier: w.Notes,
		Exe:      func() (string, error) { return filepath.Join(w.Root, "bin", "ags"), nil },
	}
	res := Result{Exit: app.Run(args)}
	res.Stdout, res.Stderr = stdout.String(), stderr.String()
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "--json" {
			if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
				w.T.Fatalf("ags %v: invalid JSON %q: %v", args, stdout.String(), err)
			}
		}
	}
	return res
}

func (w *World) MustCLI(args ...string) Result {
	w.T.Helper()
	res := w.CLI(args...)
	if res.Exit != 0 {
		w.T.Fatalf("ags %v exited %d: %s%s", args, res.Exit, res.Stdout, res.Stderr)
	}
	return res
}

func (w *World) Register() {
	w.T.Helper()
	w.MustCLI("add", w.ProjectDir, "--name", "proj", "--approve", "--accept-local")
}

func (w *World) Daemon() *daemon.Daemon {
	w.T.Helper()
	if err := os.MkdirAll(w.Paths.StateDir, 0o700); err != nil {
		w.T.Fatal(err)
	}
	log, err := os.OpenFile(w.Paths.DaemonLog(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		w.T.Fatal(err)
	}
	w.T.Cleanup(func() { log.Close() })
	d, err := daemon.New(daemon.Options{Paths: w.Paths, Notifier: w.Notes, Navette: notify.Navette{Getenv: w.getenv}, Panes: pane.Muxes{Getenv: w.getenv}, Log: log, Now: func() time.Time { return w.Now }})
	if err != nil {
		w.T.Fatal(err)
	}
	w.daemons = append(w.daemons, d)
	return d
}

func (w *World) Tick(d *daemon.Daemon, at time.Time) {
	w.T.Helper()
	w.Now = at
	if err := d.Tick(at); err != nil {
		w.T.Fatal(err)
	}
}

func (w *World) TickEvery(d *daemon.Daemon, from, to time.Time, step time.Duration) {
	w.T.Helper()
	for at := from; !at.After(to); at = at.Add(step) {
		w.Tick(d, at)
		d.Wait()
	}
}

type Run struct {
	ID           string     `json:"id"`
	Job          string     `json:"job"`
	Trigger      string     `json:"trigger"`
	Status       string     `json:"status"`
	Reason       string     `json:"reason"`
	ScheduledFor time.Time  `json:"scheduled_for"`
	LateBy       string     `json:"late_by"`
	MissedCount  int        `json:"missed_count"`
	SkippedCount int        `json:"skipped_count"`
	SkippedLast  *time.Time `json:"skipped_last"`
	ExitCode     *int       `json:"exit_code"`
	Warnings     []string   `json:"warnings"`
}

func (w *World) Runs(filters ...string) []Run {
	w.T.Helper()
	res := w.MustCLI(append([]string{"runs", "--json", "--limit", "10000"}, filters...)...)
	var runs []Run
	res.Decode(w.T, &runs)
	return runs
}

func (w *World) Show(id string) map[string]any {
	w.T.Helper()
	var detail map[string]any
	w.MustCLI("show", id, "--json").Decode(w.T, &detail)
	return detail
}

func Statuses(runs []Run) []string {
	out := make([]string, len(runs))
	for i := len(runs) - 1; i >= 0; i-- {
		label := runs[i].Status
		if runs[i].Reason != "" {
			label += " (" + strings.SplitN(runs[i].Reason, ":", 2)[0] + ")"
		}
		if runs[i].SkippedCount > 1 {
			label += fmt.Sprintf(" x%d", runs[i].SkippedCount)
		}
		out[len(runs)-1-i] = label
	}
	return out
}

func At(day, hour, minute, second int) time.Time {
	return time.Date(2026, 10, day, hour, minute, second, 0, Paris)
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type Feed struct {
	t      *testing.T
	out    *syncBuffer
	cancel context.CancelFunc
	done   chan int
}

func (w *World) Feed(args ...string) *Feed {
	w.T.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	now := w.Now
	f := &Feed{t: w.T, out: &syncBuffer{}, cancel: cancel, done: make(chan int, 1)}
	app := &cli.App{
		Getenv:       w.getenv,
		Stdin:        strings.NewReader(""),
		Stdout:       f.out,
		Stderr:       io.Discard,
		Now:          func() time.Time { return now },
		Notifier:     w.Notes,
		Context:      ctx,
		PollInterval: 10 * time.Millisecond,
	}
	go func() { f.done <- app.Run(append([]string{"feed"}, args...)) }()
	w.T.Cleanup(f.Stop)
	return f
}

func (f *Feed) Output() string { return f.out.String() }

func (f *Feed) WaitFor(text string) string {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if out := f.Output(); strings.Contains(out, text) {
			return out
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.t.Fatalf("feed never showed %q, got:\n%s", text, f.Output())
	return ""
}

func (f *Feed) Stop() {
	f.cancel()
	select {
	case <-f.done:
	case <-time.After(5 * time.Second):
		f.t.Fatal("feed did not stop")
	}
	f.done <- 0
}

func fakeNavette(root string) string {
	return fmt.Sprintf(`#!/bin/sh
key= target= previous=
for arg in "$@"; do
  case "$previous" in --key) key=$arg ;; --target) target=${arg#dispatch:} ;; esac
  previous=$arg
done
code=0 error=
if [ -n "$target" ] && [ -e %[1]s/navette.old ]; then
  code=2 error="invalid option: --target"
elif [ -n "$target" ] && [ -e %[1]s/navette.root ]; then
  allowed=$(cat %[1]s/navette.root)
  case "$target" in "$allowed"/*) ;; *) code=2 error="--target dispatch:$target : $target n'est sous aucune racine de dispatch_roots (config.yml du client) : $allowed" ;; esac
fi
if [ $code = 0 ] && [ -e %[1]s/navette.down ]; then code=1 error=$(cat %[1]s/navette.down); fi
if [ $code = 0 ] && [ -e %[1]s/navette.refused ] && [ "$key" = "$(cat %[1]s/navette.refused)" ]; then
  code=1 error="Certains champs ne sont pas valides. ; title : trop long"
fi
{
  printf 'cwd=%%s\0' "$PWD"
  printf 'bridge=%%s\0' "${CLAUDE_CODE_BRIDGE_SESSION_ID-unset}"
  printf 'pane=%%s\0' "${HERDR_PANE_ID-unset}"
  printf 'locale=%%s\0' "${LC_ALL:-${LC_CTYPE:-${LANG-}}}"
  if [ $code != 0 ]; then printf 'failed=yes\0'; fi
  printf '%%s\0' "$@"
  printf '\036'
} >> %[1]s/navette.log
if [ $code != 0 ]; then printf 'navette: %%s\n' "$error" >&2; fi
if [ $code = 2 ]; then echo "Aide : navette post --help" >&2; fi
if [ $code != 0 ]; then exit $code; fi
echo "Item 1 (fake)"
`, root)
}

const NavetteUnavailable = "serveur navette indisponible (POST /api/v1/items : Errno::ECONNREFUSED), probablement en cours de redémarrage : réessaie dans une minute"

type NavettePost struct {
	Cwd, Bridge, Pane string
	Locale            string
	Failed            bool
	Args              []string
	Flags             map[string]string
}

func (w *World) EnableNavette() {
	w.T.Helper()
	w.Write(w.Paths.MachineConfig(), strings.Replace(strings.Replace(MachineConfig,
		"channels: [desktop]", "channels: [desktop, navette]", 1),
		"unapproved]", "unapproved, no_report]", 1))
}

func (w *World) NavetteWithoutTargets(old bool) {
	w.T.Helper()
	flag := filepath.Join(w.Root, "navette.old")
	if old {
		w.Write(flag, "")
	} else {
		os.Remove(flag)
	}
}

func (w *World) NavetteDown(down bool) {
	w.T.Helper()
	flag := filepath.Join(w.Root, "navette.down")
	if down {
		w.Write(flag, NavetteUnavailable)
	} else {
		os.Remove(flag)
	}
}

func (w *World) NavetteFailsWith(message string) {
	w.T.Helper()
	w.Write(filepath.Join(w.Root, "navette.down"), message)
}

func (w *World) NavetteRefuses(key string) {
	w.T.Helper()
	w.Write(filepath.Join(w.Root, "navette.refused"), key)
}

func (w *World) NavetteDispatchesUnder(root string) {
	w.T.Helper()
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		w.T.Fatal(err)
	}
	w.Write(filepath.Join(w.Root, "navette.root"), resolved)
}

func (w *World) NavettePosts() []NavettePost {
	w.T.Helper()
	data, err := os.ReadFile(filepath.Join(w.Root, "navette.log"))
	if err != nil {
		return nil
	}
	var posts []NavettePost
	for _, record := range strings.Split(strings.TrimSuffix(string(data), "\x1e"), "\x1e") {
		fields := strings.Split(strings.TrimSuffix(record, "\x00"), "\x00")
		p := NavettePost{Flags: map[string]string{}}
		for len(fields) > 0 {
			name, value, ok := strings.Cut(fields[0], "=")
			if !ok || !map[string]bool{"cwd": true, "bridge": true, "pane": true, "locale": true, "failed": true}[name] {
				break
			}
			switch name {
			case "cwd":
				p.Cwd = value
			case "bridge":
				p.Bridge = value
			case "pane":
				p.Pane = value
			case "locale":
				p.Locale = value
			case "failed":
				p.Failed = true
			}
			fields = fields[1:]
		}
		p.Args = fields
		for i := 1; i+1 < len(fields); i += 2 {
			p.Flags[fields[i]] = fields[i+1]
		}
		posts = append(posts, p)
	}
	return posts
}

func (w *World) NavettePostsFor(key string) []NavettePost {
	w.T.Helper()
	var posts []NavettePost
	for _, p := range w.NavettePosts() {
		if p.Flags["--key"] == key && !p.Failed {
			posts = append(posts, p)
		}
	}
	return posts
}

func fakeHerdr(dir string) string {
	return fmt.Sprintf(`#!/bin/sh
dir=%[1]s
printf '%%s\n' "$*" >> "$dir/calls.log"
tabbed() { grep -l "\"tab_id\":\"$1\"" "$dir"/panes/* 2>/dev/null; }
case "$1 $2" in
"pane get")
  if [ -f "$dir/panes/$3" ]; then cat "$dir/panes/$3"; exit 0; fi
  printf '{"error":{"code":"pane_not_found","message":"pane %%s not found"}}\n' "$3"; exit 1 ;;
"tab get") printf '{"result":{"tab":{"tab_id":"%%s","pane_count":%%d}}}\n' "$3" "$(tabbed "$3" | wc -l)" ;;
"tab close") tabbed "$3" | while read -r f; do rm -f "$f"; done ;;
"pane close") rm -f "$dir/panes/$3" ;;
*) echo "fake herdr: unexpected $*" >&2; exit 2 ;;
esac
`, dir)
}

func (w *World) HerdrPane(id, tab, terminal, status string) {
	w.T.Helper()
	data, _ := json.Marshal(map[string]any{"result": map[string]any{"pane": map[string]string{
		"pane_id": id, "tab_id": tab, "terminal_id": terminal, "agent": "claude", "agent_status": status,
	}}})
	w.Write(filepath.Join(w.Root, "herdr", "panes", id), string(data))
}

func (w *World) HerdrPaneOpen(id string) bool {
	_, err := os.Stat(filepath.Join(w.Root, "herdr", "panes", id))
	return err == nil
}

func (w *World) HerdrCloses() []string {
	data, _ := os.ReadFile(filepath.Join(w.Root, "herdr", "calls.log"))
	var closes []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, " close ") {
			closes = append(closes, line)
		}
	}
	return closes
}

func (w *World) DispatchedInHerdr(paneID string) {
	w.Env["NAVETTE_DISPATCHED"] = "dispatch:" + w.ProjectDir
	w.Env["HERDR_ENV"] = "1"
	w.Env["HERDR_PANE_ID"] = paneID
}
