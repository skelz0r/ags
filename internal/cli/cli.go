package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/skelz0r/ags/internal/config"
	"github.com/skelz0r/ags/internal/diff"
	"github.com/skelz0r/ags/internal/notify"
	"github.com/skelz0r/ags/internal/paths"
	"github.com/skelz0r/ags/internal/runner"
	"github.com/skelz0r/ags/internal/state"
)

const (
	ExitOK      = 0
	ExitError   = 1
	ExitInvalid = 2

	CodeUsage         = "usage"
	CodeInvalidConfig = "invalid_config"
	CodeNotFound      = "not_found"
	CodeInsideRun     = "inside_run"
	CodeUnapproved    = "unapproved"
	CodeLocalFile     = "local_file"
	CodeBusy          = "busy"
	CodeRunFailed     = "run_failed"
	CodeNotReportable = "not_reportable"
	CodeStale         = "stale"
	CodeError         = "error"
)

type App struct {
	Getenv   func(string) string
	Stdin    io.Reader
	Stdout   io.Writer
	Stderr   io.Writer
	Now      func() time.Time
	IsTTY    bool
	Width    func() int
	Notifier runner.Notifier
	OpenTUI  func(*App) error
	Exe      func() (string, error)

	Context      context.Context
	PollInterval time.Duration
	RunCache     *state.RunCache

	json    bool
	paths   paths.Paths
	reader  *bufio.Reader
	machine *config.Machine

	relativePath []string
}

type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	exit    int
	data    any
	usage   *usage
}

func (e *Error) Error() string { return e.Message }

func usageError(format string, args ...any) *Error {
	return &Error{Code: CodeUsage, Message: fmt.Sprintf(format, args...), exit: ExitInvalid}
}

func failure(code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...), exit: ExitError}
}

func invalid(data any, issues config.Issues) *Error {
	return &Error{Code: CodeInvalidConfig, Message: issues.Error(), exit: ExitInvalid, data: data}
}

type result struct {
	data     any
	text     string
	verbatim bool
	streamed bool
}

type handler func(a *App, args []string) (result, error)

type command struct {
	run     handler
	editing bool
	summary string
}

var commands map[string]command

func init() {
	commands = map[string]command{
		"add":        {run: (*App).add, editing: true, summary: "add <path> [--name slug] [--approve] [--accept-local [--local-fingerprint f]]"},
		"remove":     {run: (*App).remove, editing: true, summary: "remove <project>"},
		"projects":   {run: (*App).projects, summary: "projects"},
		"validate":   {run: (*App).validate, summary: "validate [path]"},
		"jobs":       {run: (*App).jobs, summary: "jobs [--project p]"},
		"next":       {run: (*App).next, summary: "next <project/job> [-n 5]"},
		"run":        {run: (*App).runJob, summary: "run <project/job> [--skip-precheck] [--dry-run]"},
		"runs":       {run: (*App).runs, summary: "runs [--project p] [--job j] [--status s] [--since 7d] [--limit n]"},
		"show":       {run: (*App).show, summary: "show <run>"},
		"feed":       {run: (*App).feed, summary: "feed [--project p] [--job j] [--since 24h] [--all] [--no-follow]"},
		"seen":       {run: (*App).seen, summary: "seen [--ttl 30d] [--counted] [key...]"},
		"snooze":     {run: (*App).snooze, summary: "snooze <run> <key...> --for 7d [--above n] [--reason text]"},
		"snoozes":    {run: (*App).snoozes, summary: "snoozes [project[/job]]"},
		"report":     {run: (*App).report, summary: "report <run> --status done|nothing|failed|blocked --summary text [--ref r]"},
		"pause":      {run: (*App).pause, editing: true, summary: "pause <project[/job]>"},
		"resume":     {run: (*App).resume, editing: true, summary: "resume <project[/job]>"},
		"action":     {run: (*App).action, editing: true, summary: "action <inbox item key> --label <label> [--reason text]|--free-text"},
		"unmute":     {run: (*App).unmute, editing: true, summary: "unmute <project/job> [signal] | --list"},
		"approve":    {run: (*App).approve, editing: true, summary: "approve <project[/job]> [--yes] [--fingerprints f1,f2]"},
		"new":        {run: (*App).newJob, editing: true, summary: "new <project/job> --schedule cron --prompt text [--local] [--command c] [--precheck sh]"},
		"edit":       {run: (*App).edit, editing: true, summary: "edit <project/job>"},
		"delete":     {run: (*App).deleteJob, editing: true, summary: "delete <project/job> [--yes]"},
		"install":    {run: (*App).install, editing: true, summary: "install"},
		"uninstall":  {run: (*App).uninstall, editing: true, summary: "uninstall"},
		"daemon":     {run: (*App).daemon, summary: "daemon"},
		"doctor":     {run: (*App).doctor, summary: "doctor"},
		"attention":  {run: (*App).attention, summary: "attention"},
		"completion": {run: (*App).completion, summary: "completion zsh"},
	}
}

const systemPath = "/usr/bin:/bin:/usr/sbin:/sbin"

func Main(args []string, openTUI func(*App) error) int {
	searchPath, relative := paths.AbsoluteOnly(os.Getenv("PATH"))
	if searchPath == "" {
		searchPath = systemPath
	}
	os.Setenv("PATH", searchPath)
	app := &App{
		Getenv:  os.Getenv,
		Stdin:   os.Stdin,
		Stdout:  os.Stdout,
		Stderr:  os.Stderr,
		Now:     time.Now,
		IsTTY:   isTerminal(os.Stdin) && isTerminal(os.Stdout),
		Width:   func() int { return terminalWidth(os.Stdout.Fd()) },
		Exe:     os.Executable,
		OpenTUI: openTUI,

		relativePath: relative,
	}
	app.Notifier = notify.Desktop{Machine: func() *config.Machine {
		m, _ := config.LoadMachine(paths.FromEnv().MachineConfig())
		return m
	}}
	return app.Run(args)
}

func (a *App) Run(args []string) int {
	if len(args) > 0 && args[0] == completeCommand {
		a.setup()
		return a.complete(args[1:])
	}
	var rest []string
	for i, arg := range args {
		if arg == "--" {
			rest = append(rest, args[i:]...)
			break
		}
		if arg == "--json" {
			a.json = true
			continue
		}
		rest = append(rest, arg)
	}
	a.setup()

	if len(rest) == 0 {
		if a.json || a.OpenTUI == nil {
			return a.emit(result{}, usageError("usage: ags <command>, see ags help"))
		}
		if err := a.OpenTUI(a); err != nil {
			fmt.Fprintln(a.Stderr, "ags: "+diff.VisibleText(err.Error()))
			return ExitError
		}
		return ExitOK
	}
	name := rest[0]
	if name == "help" || name == "--help" || name == "-h" {
		return a.emit(result{text: helpText()}, nil)
	}
	cmd, ok := commands[name]
	if !ok {
		return a.emit(result{}, usageError("unknown command %q, see ags help", name))
	}
	if cmd.editing {
		if err := a.refuseInsideRun(name); err != nil {
			return a.emit(result{}, err)
		}
	}
	res, err := cmd.run(a, rest[1:])
	return a.emit(res, err)
}

func (a *App) setup() {
	if a.Now == nil {
		a.Now = time.Now
	}
	if a.Exe == nil {
		a.Exe = os.Executable
	}
	a.paths = paths.Resolve(a.Getenv)
	a.reader = bufio.NewReader(a.Stdin)
}

func (a *App) refuseInsideRun(name string) error {
	if runID := a.Getenv("AGS_RUN_ID"); runID != "" {
		return failure(CodeInsideRun, "ags %s refuses to run inside a scheduled run (AGS_RUN_ID=%s)", name, runID)
	}
	return nil
}

var commandOrder = []string{"add", "remove", "projects", "validate", "jobs", "next", "run", "runs", "show", "feed", "report", "seen", "snooze", "snoozes", "pause", "resume", "approve", "action", "unmute", "new", "edit", "delete", "install", "uninstall", "daemon", "doctor", "attention", "completion"}

func helpText() string {
	var b strings.Builder
	b.WriteString("ags: schedule coding agents\n\nusage:\n  ags                 open the TUI\n")
	for _, name := range commandOrder {
		fmt.Fprintf(&b, "  ags %s\n", commands[name].summary)
	}
	b.WriteString("\nevery command accepts --json: {\"ok\", \"data\", \"error\": {\"code\", \"message\"}}\nexit codes: 0 ok, 1 error, 2 invalid config or usage\n")
	return b.String()
}

type envelope struct {
	OK    bool   `json:"ok"`
	Data  any    `json:"data"`
	Error *Error `json:"error"`
}

func (a *App) emit(res result, err error) int {
	var cliErr *Error
	if err != nil && !errors.As(err, &cliErr) {
		cliErr = failure(CodeError, "%v", err)
	}
	if res.streamed && cliErr == nil {
		return ExitOK
	}
	if a.json {
		env := envelope{OK: cliErr == nil, Data: res.data, Error: cliErr}
		if cliErr != nil && cliErr.data != nil {
			env.Data = cliErr.data
		}
		enc := json.NewEncoder(a.Stdout)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		enc.Encode(env)
	} else {
		if !res.verbatim {
			res.text = diff.VisibleText(res.text)
		}
		if res.text != "" {
			fmt.Fprint(a.Stdout, strings.TrimRight(res.text, "\n")+"\n")
		}
		if cliErr != nil {
			fmt.Fprintln(a.Stderr, "ags: "+diff.VisibleText(cliErr.Message))
		}
	}
	if cliErr != nil {
		return cliErr.exit
	}
	return ExitOK
}

type flags struct {
	*flag.FlagSet
	positional []string
}

func newFlags(name string) *flags {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return &flags{FlagSet: fs}
}

func (f *flags) parse(args []string, minPos, maxPos int) error {
	for len(args) > 0 {
		if args[0] == "--" {
			f.positional = append(f.positional, args[1:]...)
			break
		}
		if args[0] == "-" || !strings.HasPrefix(args[0], "-") {
			f.positional = append(f.positional, args[0])
			args = args[1:]
			continue
		}
		width := min(f.width(args[0]), len(args))
		if err := f.FlagSet.Parse(args[:width]); errors.Is(err, flag.ErrHelp) {
			e := usageError("usage: ags %s", commands[f.Name()].summary)
			e.usage = f.usage(maxPos)
			return e
		} else if err != nil {
			return usageError("%s: %v", f.Name(), err)
		}
		args = args[width:]
	}
	if len(f.positional) < minPos || len(f.positional) > maxPos {
		return usageError("usage: ags %s", commands[f.Name()].summary)
	}
	return nil
}

func (f *flags) width(arg string) int {
	name, _, inline := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-"), "=")
	defined := f.Lookup(name)
	if inline || defined == nil {
		return 1
	}
	if _, boolean := defined.Value.(interface{ IsBoolFlag() bool }); boolean {
		return 1
	}
	return 2
}

func (a *App) store() (*state.Store, error) {
	store, err := state.Open(a.paths)
	if err != nil {
		return nil, err
	}
	store.Cache = a.RunCache
	return store, nil
}

func (a *App) loadMachine() (*config.Machine, config.Issues) {
	m, issues := config.LoadMachine(a.paths.MachineConfig())
	a.machine = m
	return m, issues
}

func (a *App) load(loader config.Loader, name, dir string) (*config.Project, config.Issues) {
	p, issues := a.loadRecordingTracked(loader, name, dir)
	if p == nil {
		return nil, issues
	}
	if p.LocalSum == "" {
		return p, issues
	}
	st, err := a.readState()
	if err != nil {
		return nil, config.Issues{{File: a.paths.StateFile(), Message: fmt.Sprintf("cannot tell whether %s was refused: %v", p.LocalFile, err)}}
	}
	if refused := st.CheckLocal(p); len(refused) > 0 {
		return nil, refused
	}
	return p, issues
}

func (a *App) loadRecordingTracked(loader config.Loader, name, dir string) (*config.Project, config.Issues) {
	p, issues := loader.Load(name, dir)
	if sum := issues.TrackedLocalSum(); sum != "" {
		if err := a.rememberTracked(filepath.Join(dir, config.LocalFileName), sum); err != nil {
			fmt.Fprintf(a.Stderr, "ags: the refusal of %s is not remembered: %s\n", config.LocalFileName, diff.VisibleLine(err.Error()))
		}
	}
	return p, issues
}

func (a *App) rememberTracked(path, sum string) error {
	store, err := a.store()
	if err != nil {
		return err
	}
	return store.Update(func(st *state.State) error {
		st.RefuseLocal(path, sum)
		return nil
	})
}

func (a *App) readState() (*state.State, error) {
	store, err := a.store()
	if err != nil {
		return nil, err
	}
	return store.Read()
}

func (a *App) interactive() bool {
	return a.IsTTY && !a.json && !a.dispatched()
}

func (a *App) registry() (*config.Registry, error) {
	return config.LoadRegistry(a.paths.Registry())
}

func (a *App) expandPath(p string) (string, error) {
	p = paths.ExpandHome(p, a.Getenv("HOME"))
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	return abs, nil
}

func (a *App) confirm(question string) bool {
	if !a.IsTTY || a.json {
		return false
	}
	fmt.Fprintf(a.Stdout, "%s [y/N] ", diff.VisibleLine(question))
	line, _ := a.reader.ReadString('\n')
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes"
}

type target struct {
	entry   config.Entry
	project *config.Project
	job     *config.Job
	jobName string
}

func splitTarget(s string) (string, string) {
	project, job, _ := strings.Cut(s, "/")
	return project, job
}

func (a *App) resolve(spec string, needJob bool) (*target, error) {
	projectName, jobName := splitTarget(spec)
	if needJob && jobName == "" {
		return nil, usageError("expected <project>/<job>, got %q", spec)
	}
	reg, err := a.registry()
	if err != nil {
		return nil, err
	}
	entry := reg.Find(projectName)
	if entry == nil {
		return nil, failure(CodeNotFound, "project %q is not registered, see ags projects", projectName)
	}
	m, machineIssues := a.loadMachine()
	p, issues := a.load(config.Loader{Machine: m}, entry.Name, entry.Path)
	if all := append(machineIssues, issues...); len(all) > 0 {
		return nil, invalid(map[string]any{"errors": all}, all)
	}
	t := &target{entry: *entry, project: p, jobName: jobName}
	if jobName != "" {
		t.job = p.Job(jobName)
		if t.job == nil {
			return nil, failure(CodeNotFound, "job %q not found in project %q", jobName, projectName)
		}
	}
	return t, nil
}

func (a *App) wrap(text string) string {
	if a.Width == nil || a.json {
		return text
	}
	return diff.Wrap(text, a.Width())
}

func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
