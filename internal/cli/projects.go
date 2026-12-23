package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/skelz0r/ags/internal/config"
	"github.com/skelz0r/ags/internal/diff"
	"github.com/skelz0r/ags/internal/paths"
	"github.com/skelz0r/ags/internal/state"
)

var slugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

func slugify(name string) string {
	name = strings.ToLower(strings.TrimPrefix(name, "."))
	name = regexp.MustCompile(`[^a-z0-9._-]+`).ReplaceAllString(name, "-")
	return strings.Trim(name, "-")
}

type projectView struct {
	Name     string        `json:"name"`
	Path     string        `json:"path"`
	Jobs     []JobView     `json:"jobs"`
	Errors   config.Issues `json:"errors,omitempty"`
	Warnings config.Issues `json:"warnings,omitempty"`

	LocalPreprompt string `json:"local_preprompt,omitempty"`
}

func LocalPrepromptNote(preprompt string) string {
	if preprompt == "" {
		return ""
	}
	text := strings.ReplaceAll(strings.TrimRight(preprompt, "\n"), "\n", "\n  ")
	return config.LocalFileName + " adds this preprompt to every prompt, outside the approval:\n  " + text + "\n"
}

func (a *App) add(args []string) (result, error) {
	f := newFlags("add")
	name := f.String("name", "", "")
	approve := f.Bool("approve", false, "")
	acceptLocal := f.Bool("accept-local", false, "")
	reviewed := f.String("local-fingerprint", "", "")
	if err := f.parse(args, 1, 1); err != nil {
		return result{}, err
	}
	if *approve && a.dispatched() {
		return result{}, usageError("a session started from the inbox cannot approve: ags add without --approve, then the person approves from the inbox")
	}
	if *acceptLocal && a.dispatched() {
		return result{}, usageError("a session started from the inbox cannot accept a local file: the person runs ags add in a terminal")
	}
	dir, err := a.expandPath(f.positional[0])
	if err != nil {
		return result{}, err
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return result{}, failure(CodeNotFound, "%s is not a directory", dir)
	}
	if *name == "" {
		*name = slugify(filepath.Base(dir))
		if dir == a.Getenv("HOME") {
			*name = "home"
		}
	}
	if !slugPattern.MatchString(*name) {
		return result{}, usageError("invalid project name %q: use [a-z0-9._-]", *name)
	}
	reg, err := a.registry()
	if err != nil {
		return result{}, err
	}
	if err := unregistered(reg, *name, dir); err != nil {
		return result{}, err
	}
	m, machineIssues := a.loadMachine()
	p, issues := a.loadRecordingTracked(config.Loader{Machine: m}, *name, dir)
	if all := append(machineIssues, issues...); len(all) > 0 {
		return result{}, invalid(map[string]any{"errors": all}, all)
	}
	localFile := diff.Visible(p.LocalReview)
	shown := fmt.Sprintf("--- %s (runs without approval)\n%s\n", config.LocalFileName, a.wrap(localFile))
	refuse := func(message string) (result, error) {
		return result{text: shown, verbatim: true}, &Error{Code: CodeLocalFile, Message: message, exit: ExitInvalid, data: map[string]any{"local_file": localFile, "local_fingerprint": p.LocalReviewFingerprint()}}
	}
	if *reviewed != "" && *reviewed != p.LocalReviewFingerprint() {
		return refuse(fmt.Sprintf("the %s of %s changed since it was reviewed: review it again", config.LocalFileName, dir))
	}
	if localFile != "" && !*acceptLocal {
		if !a.interactive() {
			return refuse(fmt.Sprintf("%s has a %s, which runs without approval: read it, then pass --accept-local", dir, config.LocalFileName))
		}
		fmt.Fprint(a.Stdout, shown)
		if !a.confirm(fmt.Sprintf("Register %s with this local file?", *name)) {
			return result{}, failure(CodeLocalFile, "not registered")
		}
	}
	store, err := a.store()
	if err != nil {
		return result{}, err
	}
	err = config.UpdateRegistry(a.paths.Registry(), a.paths.RegistryLock(), func(reg *config.Registry) error {
		if err := unregistered(reg, *name, dir); err != nil {
			return err
		}
		if err := store.Update(func(st *state.State) error {
			st.ForgetApprovals(ofProject(*name))
			st.MarkShared(p)
			st.AcceptLocal(p)
			return nil
		}); err != nil {
			return err
		}
		reg.Add(config.Entry{Name: *name, Path: dir})
		return nil
	})
	if err != nil {
		return result{}, err
	}
	var text strings.Builder
	fmt.Fprintf(&text, "added %s (%s), %d job(s)\n", *name, paths.Abbreviate(dir, a.Getenv("HOME")), len(p.Jobs))
	for _, w := range p.Warnings {
		fmt.Fprintf(&text, "warning: %s\n", w)
	}
	st, err := store.Read()
	if err != nil {
		return result{}, err
	}
	var pending []*config.Job
	for _, j := range p.Jobs {
		if !st.Approved(j) {
			pending = append(pending, j)
		}
	}
	approved := []string{}
	if len(pending) > 0 && !*approve && a.interactive() {
		var summary strings.Builder
		for _, j := range pending {
			text := a.wrap(diff.Visible(st.Review(j).After + j.LocalText()))
			fmt.Fprintf(a.Stdout, "--- %s\n%s\n", j.Key(), text)
			summary.WriteString(reviewSummary(j, text))
		}
		fmt.Fprint(a.Stdout, summary.String())
		*approve = a.confirm(fmt.Sprintf("Approve these %d job(s)?", len(pending)))
	}
	if *approve {
		if err := approveJobs(store, pending, a.Now()); err != nil {
			return result{}, err
		}
		for _, j := range pending {
			approved = append(approved, j.Key())
		}
		if len(pending) > 0 {
			fmt.Fprintf(&text, "approved %d job(s)\n", len(pending))
		}
	} else if len(pending) > 0 {
		fmt.Fprintf(&text, "%d job(s) wait for approval: ags approve %s\n", len(pending), *name)
	}
	st, _ = store.Read()
	view := projectView{Name: *name, Path: dir, Warnings: p.Warnings, Jobs: []JobView{}, LocalPreprompt: diff.Visible(p.LocalPreprompt)}
	for _, j := range p.Jobs {
		view.Jobs = append(view.Jobs, jobView(j, st, a.Now(), 1, a.Getenv("HOME")))
	}
	return result{data: map[string]any{"project": view, "approved": approved, "local_file": localFile}, text: text.String()}, nil
}

func unregistered(reg *config.Registry, name, dir string) error {
	if existing := reg.Find(name); existing != nil {
		return failure(CodeError, "a project named %q is already registered at %s: pass --name", name, existing.Path)
	}
	if existing := reg.FindPath(dir); existing != nil {
		return failure(CodeError, "%s is already registered as %q", dir, existing.Name)
	}
	return nil
}

func approveJobs(store *state.Store, jobs []*config.Job, now time.Time) error {
	return store.Update(func(st *state.State) error {
		for _, j := range jobs {
			st.Approve(j, now)
		}
		return nil
	})
}

func (a *App) remove(args []string) (result, error) {
	f := newFlags("remove")
	if err := f.parse(args, 1, 1); err != nil {
		return result{}, err
	}
	name := f.positional[0]
	if err := a.readableState(); err != nil {
		return result{}, err
	}
	err := config.UpdateRegistry(a.paths.Registry(), a.paths.RegistryLock(), func(reg *config.Registry) error {
		if !reg.Remove(name) {
			return failure(CodeNotFound, "project %q is not registered", name)
		}
		return nil
	})
	if err != nil {
		return result{}, err
	}
	if err := a.forgetJobs(ofProject(name)); err != nil {
		return result{}, err
	}
	running, err := a.runningIn(name)
	if err != nil {
		return result{}, err
	}
	text := "removed " + name + ", its history is kept"
	for _, r := range running {
		text += fmt.Sprintf("\nrun %s of %s is in progress: a command already started goes on to its end", r.ID, r.Key())
	}
	return result{data: map[string]any{"removed": name, "running": runIDs(running)}, text: text}, nil
}

func (a *App) runningIn(project string) ([]*state.Run, error) {
	store, err := a.store()
	if err != nil {
		return nil, err
	}
	runs, err := store.ListRuns(state.Filter{Project: project, Status: state.StatusRunning})
	return slices.DeleteFunc(runs, func(r *state.Run) bool { return !r.OwnerAlive() }), err
}

func runIDs(runs []*state.Run) []string {
	ids := []string{}
	for _, r := range runs {
		ids = append(ids, r.ID)
	}
	return ids
}

func (a *App) readableState() error {
	store, err := a.store()
	if err != nil {
		return err
	}
	_, err = store.Read()
	return err
}

func ofProject(name string) func(key string) bool {
	return func(key string) bool { return strings.HasPrefix(key, name+"/") }
}

func (a *App) forgetJobs(matches func(key string) bool) error {
	store, err := a.store()
	if err != nil {
		return err
	}
	return store.Update(func(st *state.State) error {
		for key := range st.Cursors {
			if matches(key) {
				st.ForgetCursor(key)
			}
		}
		st.ForgetApprovals(matches)
		return nil
	})
}

func (a *App) projects(args []string) (result, error) {
	f := newFlags("projects")
	if err := f.parse(args, 0, 0); err != nil {
		return result{}, err
	}
	views, err := a.loadAll("")
	if err != nil {
		return result{}, err
	}
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "PROJECT\tJOBS\tPATH\tSTATUS")
	for _, v := range views {
		status := "ok"
		if len(v.Errors) > 0 {
			status = "invalid: " + v.Errors[0].String()
		}
		fmt.Fprintf(w, "%s\t%d\t%s\t%s\n", v.Name, len(v.Jobs), oneLine(paths.Abbreviate(v.Path, a.Getenv("HOME"))), status)
	}
	w.Flush()
	text := diff.VisibleText(b.String())
	for _, v := range views {
		if v.LocalPreprompt != "" {
			text += fmt.Sprintf("%s: %s", v.Name, LocalPrepromptNote(v.LocalPreprompt))
		}
	}
	return result{data: views, text: text, verbatim: true}, nil
}

func (a *App) loadAll(only string) ([]projectView, error) {
	reg, err := a.registry()
	if err != nil {
		return nil, err
	}
	if only != "" && reg.Find(only) == nil {
		return nil, failure(CodeNotFound, "project %q is not registered", only)
	}
	store, err := a.store()
	if err != nil {
		return nil, err
	}
	st, err := store.Read()
	if err != nil {
		return nil, err
	}
	m, machineIssues := a.loadMachine()
	views := []projectView{}
	for _, entry := range reg.Projects {
		if only != "" && entry.Name != only {
			continue
		}
		view := projectView{Name: entry.Name, Path: entry.Path, Jobs: []JobView{}}
		p, issues := a.load(config.Loader{Machine: m, SkipIgnoreCheck: true}, entry.Name, entry.Path)
		if all := append(append(config.Issues{}, machineIssues...), issues...); len(all) > 0 {
			view.Errors = all
		} else {
			view.Warnings = p.Warnings
			view.LocalPreprompt = diff.Visible(p.LocalPreprompt)
			for _, j := range p.Jobs {
				jv := jobView(j, st, a.Now(), 1, a.Getenv("HOME"))
				if runs, _ := store.ListRuns(state.Filter{Project: j.Project, Job: j.Name, Limit: 1}); len(runs) > 0 {
					rv := runView(store, runs[0])
					jv.LastRun = &rv
				}
				view.Jobs = append(view.Jobs, jv)
			}
		}
		views = append(views, view)
	}
	return views, nil
}

type validation struct {
	Project  string        `json:"project"`
	Path     string        `json:"path"`
	Valid    bool          `json:"valid"`
	Errors   config.Issues `json:"errors"`
	Warnings config.Issues `json:"warnings"`
	Jobs     []JobView     `json:"jobs"`

	LocalPreprompt string `json:"local_preprompt,omitempty"`
}

func (a *App) validate(args []string) (result, error) {
	f := newFlags("validate")
	if err := f.parse(args, 0, 1); err != nil {
		return result{}, err
	}
	target := "."
	if len(f.positional) == 1 {
		target = f.positional[0]
	}
	dir, err := a.expandPath(target)
	if err != nil {
		return result{}, err
	}
	name := slugify(filepath.Base(dir))
	if reg, err := a.registry(); err == nil {
		if entry := reg.FindPath(dir); entry != nil {
			name = entry.Name
		}
	}
	m, machineIssues := a.loadMachine()
	p, issues := a.load(config.Loader{Machine: m}, name, dir)
	v := validation{Project: name, Path: dir, Errors: append(machineIssues, issues...), Warnings: config.Issues{}, Jobs: []JobView{}}
	if v.Errors == nil {
		v.Errors = config.Issues{}
	}
	var st *state.State
	if store, err := a.store(); err == nil {
		st, _ = store.Read()
	}
	if p != nil {
		v.Warnings = append(v.Warnings, p.Warnings...)
		v.LocalPreprompt = diff.Visible(p.LocalPreprompt)
		for _, j := range p.Jobs {
			v.Jobs = append(v.Jobs, jobView(j, st, a.Now(), 3, a.Getenv("HOME")))
		}
	}
	v.Valid = len(v.Errors) == 0
	var b strings.Builder
	for _, issue := range v.Errors {
		fmt.Fprintf(&b, "error: %s\n", issue)
	}
	for _, issue := range v.Warnings {
		fmt.Fprintf(&b, "warning: %s\n", issue)
	}
	text := diff.VisibleText(b.String()) + LocalPrepromptNote(v.LocalPreprompt)
	b.Reset()
	for _, j := range v.Jobs {
		fmt.Fprintf(&b, "%s (%s, %s, command %s)%s\n", j.Name, j.Origin, oneLine(j.Description), oneLine(j.Command), flagsOf(j))
		for _, t := range j.Next {
			fmt.Fprintf(&b, "  %s\n", formatTime(t, p.Location))
		}
	}
	if !v.Valid {
		return result{}, &Error{Code: CodeInvalidConfig, Message: v.Errors.Error(), exit: ExitInvalid, data: v}
	}
	if len(v.Jobs) == 0 {
		b.WriteString("valid, no jobs\n")
	}
	return result{data: v, text: text + diff.VisibleText(b.String()), verbatim: true}, nil
}

func flagsOf(j JobView) string {
	var out []string
	if !j.Enabled {
		out = append(out, "paused")
	}
	if !j.Approved {
		out = append(out, "unapproved")
	}
	if len(out) == 0 {
		return ""
	}
	return " [" + strings.Join(out, ", ") + "]"
}

func formatTime(t time.Time, loc *time.Location) string {
	if loc != nil {
		t = t.In(loc)
	}
	return t.Format("Mon 2006-01-02 15:04 MST")
}

func (a *App) jobs(args []string) (result, error) {
	f := newFlags("jobs")
	project := f.String("project", "", "")
	if err := f.parse(args, 0, 0); err != nil {
		return result{}, err
	}
	views, err := a.loadAll(*project)
	if err != nil {
		return result{}, err
	}
	jobs := []JobView{}
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "JOB\tSCHEDULE\tCOMMAND\tORIGIN\tNEXT\tLAST")
	var errs config.Issues
	for _, v := range views {
		errs = append(errs, v.Errors...)
		for _, j := range v.Jobs {
			jobs = append(jobs, j)
			next := "-"
			if len(j.Next) > 0 {
				next = j.Next[0].Format("Mon 01-02 15:04")
			}
			last := "-"
			if j.LastRun != nil {
				last = j.LastRun.LastScheduled().Local().Format("01-02 15:04") + " " + StatusLabel(j.LastRun.Status, j.LastRun.Reason)
			}
			fmt.Fprintf(w, "%s%s\t%s\t%s\t%s\t%s\t%s\n", j.Key, flagsOf(j), oneLine(j.Description), oneLine(j.Command), j.Origin, next, last)
		}
	}
	w.Flush()
	for _, e := range errs {
		fmt.Fprintf(&b, "error: %s\n", e)
	}
	if errs == nil {
		errs = config.Issues{}
	}
	return result{data: map[string]any{"jobs": jobs, "errors": errs}, text: b.String()}, nil
}

func (a *App) next(args []string) (result, error) {
	f := newFlags("next")
	n := f.Int("n", 5, "")
	if err := f.parse(args, 1, 1); err != nil {
		return result{}, err
	}
	t, err := a.resolve(f.positional[0], true)
	if err != nil {
		return result{}, err
	}
	times := t.job.Schedule.NextN(a.Now(), *n)
	var b strings.Builder
	for _, tm := range times {
		fmt.Fprintln(&b, formatTime(tm, t.project.Location))
	}
	if times == nil {
		times = []time.Time{}
	}
	return result{data: map[string]any{"job": t.job.Key(), "schedule": t.job.ScheduleExpr, "timezone": t.project.Timezone, "next": times}, text: b.String()}, nil
}
