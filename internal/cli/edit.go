package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/skelz0r/ags/internal/config"
	"github.com/skelz0r/ags/internal/diff"
	"github.com/skelz0r/ags/internal/state"
)

func (a *App) writeEdit(t *target, file string, edit config.Edit) (*config.Project, error) {
	return a.writeEdits(t, map[string]config.Edit{file: edit}, []string{file})
}

func (a *App) writeEdits(t *target, edits map[string]config.Edit, order []string) (*config.Project, error) {
	updated := map[string][]byte{}
	for file, edit := range edits {
		data, err := os.ReadFile(file)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		if len(strings.TrimSpace(string(data))) == 0 && file == t.project.SharedFile {
			data = []byte("version: 1\n")
		}
		if updated[file], err = config.ApplyEdit(data, edit); err != nil {
			return nil, failure(CodeError, "%s: %v", file, err)
		}
	}
	if (config.Loader{}).LocalSum(t.project.LocalFile) != t.project.LocalSum {
		return nil, failure(CodeStale, "%s changed since this command read it: nothing written, run it again", t.project.LocalFile)
	}
	m, machineIssues := a.loadMachine()
	p, issues := config.Loader{Machine: m, Overrides: updated, SkipIgnoreCheck: true}.Load(t.project.Name, t.project.Dir)
	if issues = append(machineIssues, issues...); len(issues) > 0 {
		return nil, invalid(map[string]any{"errors": issues}, issues)
	}
	if updated[p.LocalFile] != nil {
		if err := a.keepAccepted(t.project, p); err != nil {
			return nil, err
		}
	}
	for _, file := range order {
		data, ok := updated[file]
		if !ok {
			continue
		}
		mode := os.FileMode(0o644)
		if info, err := os.Stat(file); err == nil {
			mode = info.Mode().Perm()
		}
		if err := config.WriteFileAtomic(file, data, mode); err != nil {
			return nil, err
		}
	}
	t.project.LocalSum = config.Loader{}.LocalSum(t.project.LocalFile)
	return p, nil
}

func (a *App) keepAccepted(read, written *config.Project) error {
	st, err := a.readState()
	if err != nil {
		return err
	}
	if refused := st.CheckLocal(read); len(refused) > 0 {
		return invalid(map[string]any{"errors": refused}, refused)
	}
	if len(st.CheckLocal(written)) == 0 {
		return nil
	}
	store, err := a.store()
	if err != nil {
		return err
	}
	return store.Update(func(st *state.State) error {
		st.AcceptLocal(written)
		return nil
	})
}

func (a *App) setEnabled(args []string, name string, enabled bool) (result, []*config.Job, error) {
	f := newFlags(name)
	if err := f.parse(args, 1, 1); err != nil {
		return result{}, nil, err
	}
	t, err := a.resolve(f.positional[0], false)
	if err != nil {
		return result{}, nil, err
	}
	jobs := t.project.Jobs
	if t.job != nil {
		jobs = []*config.Job{t.job}
	}
	value := fmt.Sprint(enabled)
	var changed []string
	for _, j := range jobs {
		if j.Enabled == enabled {
			continue
		}
		if _, err := a.writeEdit(t, t.project.LocalFile, config.SetJobField(j.Name, "enabled", value)); err != nil {
			return result{}, nil, err
		}
		changed = append(changed, j.Key())
	}
	verb := map[bool]string{true: "resumed", false: "paused"}[enabled]
	text := "nothing to do"
	if len(changed) > 0 {
		text = verb + " " + strings.Join(changed, ", ") + " in " + config.LocalFileName
	}
	if changed == nil {
		changed = []string{}
	}
	return result{data: map[string]any{verb: changed}, text: text}, jobs, nil
}

func (a *App) pause(args []string) (result, error) {
	res, _, err := a.setEnabled(args, "pause", false)
	var refused *Error
	if errors.As(err, &refused) && refused.Code == CodeInvalidConfig {
		return a.pauseKept(args, refused)
	}
	return res, err
}

func (a *App) pauseKept(args []string, refused *Error) (result, error) {
	f := newFlags("pause")
	if err := f.parse(args, 1, 1); err != nil {
		return result{}, err
	}
	name, jobName := splitTarget(f.positional[0])
	reg, err := a.registry()
	if err != nil {
		return result{}, err
	}
	entry := reg.Find(name)
	if entry == nil {
		return result{}, refused
	}
	pausable, issues := config.Loader{}.Pausable(name, entry.Path)
	if len(issues) > 0 {
		return result{}, refused
	}
	store, err := a.store()
	if err != nil {
		return result{}, err
	}
	st, err := store.Read()
	if err != nil {
		return result{}, err
	}
	var kept []string
	for key := range st.Cursors {
		project, job := splitTarget(key)
		if _, absent := st.AbsentSince[key]; project == name && !absent && (jobName == "" || job == jobName) && pausable(job) {
			kept = append(kept, job)
		}
	}
	if len(kept) == 0 {
		return result{}, refused
	}
	sort.Strings(kept)
	file := filepath.Join(entry.Path, config.LocalFileName)
	data, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return result{}, err
	}
	paused := make([]string, len(kept))
	for i, job := range kept {
		if data, err = config.ApplyEdit(data, config.SetJobField(job, "enabled", "false")); err != nil {
			return result{}, failure(CodeError, "%s: %v", file, err)
		}
		paused[i] = name + "/" + job
	}
	m, remaining := a.loadMachine()
	edited := config.Loader{Machine: m, Overrides: map[string][]byte{file: data}}
	if _, issues := edited.Pausable(name, entry.Path); len(issues) > 0 {
		return result{}, invalid(nil, issues)
	}
	_, issues = edited.Load(name, entry.Path)
	remaining = append(remaining, issues...)
	before := &config.Project{Name: name, LocalFile: file, LocalSum: config.Loader{}.LocalSum(file)}
	written := &config.Project{Name: name, LocalFile: file, LocalSum: edited.LocalSum(file)}
	if err := store.Update(func(st *state.State) error {
		if len(st.CheckLocal(before)) > 0 {
			st.RefuseLocal(file, written.LocalSum)
		} else {
			st.AcceptLocal(written)
		}
		remaining = append(remaining, st.CheckLocal(written)...)
		return nil
	}); err != nil {
		return result{}, err
	}
	mode := os.FileMode(0o644)
	if info, err := os.Stat(file); err == nil {
		mode = info.Mode().Perm()
	}
	if err := config.WriteFileAtomic(file, data, mode); err != nil {
		return result{}, err
	}
	text := "paused " + strings.Join(paused, ", ") + " in " + config.LocalFileName
	if len(remaining) > 0 {
		text += ", the config is still invalid:\n" + remaining.Error()
	}
	return result{data: map[string]any{"paused": paused, "invalid": remaining.Error()}, text: text}, nil
}

func (a *App) resume(args []string) (result, error) {
	res, jobs, err := a.setEnabled(args, "resume", true)
	if err != nil {
		return res, err
	}
	store, err := a.store()
	if err != nil {
		return result{}, err
	}
	closed, err := closeCircuits(store, jobs, a.Now(), false)
	if err != nil {
		return result{}, err
	}
	if len(closed) > 0 {
		res.text = strings.TrimPrefix(res.text+"\n"+strings.Join(closed, "\n"), "nothing to do\n")
	}
	return res, nil
}

type approvalView struct {
	Job         string `json:"job"`
	First       bool   `json:"first"`
	Diff        string `json:"diff"`
	Note        string `json:"note,omitempty"`
	Fingerprint string `json:"fingerprint"`
	LocalText   string `json:"local_text,omitempty"`
}

func (a *App) approve(args []string) (result, error) {
	f := newFlags("approve")
	yes := f.Bool("yes", false, "")
	reviewed := f.String("fingerprints", "", "")
	if err := f.parse(args, 1, 1); err != nil {
		return result{}, err
	}
	if *reviewed != "" {
		for _, f := range strings.Split(*reviewed, ",") {
			if len(f) < config.PinnedFingerprint {
				return result{}, usageError("--fingerprints: %q is too short, pass at least %d characters of each fingerprint", f, config.PinnedFingerprint)
			}
		}
	}
	p, err := a.refusedLocal(f.positional[0])
	if err != nil {
		return result{}, err
	}
	if p != nil {
		return a.approveLocalFile(p, *yes, *reviewed)
	}
	t, err := a.resolve(f.positional[0], false)
	if err != nil {
		return result{}, err
	}
	store, err := a.store()
	if err != nil {
		return result{}, err
	}
	st, err := store.Read()
	if err != nil {
		return result{}, err
	}
	jobs := t.project.Jobs
	if t.job != nil {
		jobs = []*config.Job{t.job}
	}
	var pending []*config.Job
	views := []approvalView{}
	var b, summary strings.Builder
	bold, added, removed := plain, plain, plain
	if a.colorOutput() {
		bold, added, removed = sgr("1"), sgr("32"), sgr("31")
	}
	for _, j := range jobs {
		if st.Approved(j) {
			continue
		}
		pending = append(pending, j)
		review := st.Review(j)
		v := approvalView{Job: j.Key(), First: review.First, Diff: diff.ApprovalLines(review.Before, review.After), Note: review.Note, Fingerprint: review.Fingerprint, LocalText: diff.Visible(j.LocalText())}
		views = append(views, v)
		head := "--- " + j.Key()
		if v.First {
			head += " (never approved)"
		}
		b.WriteString(bold(head) + "\n")
		if v.Note != "" {
			b.WriteString(a.wrap(v.Note + "\n"))
		}
		for _, l := range diff.Style(a.wrap(v.Diff), added, removed) {
			b.WriteString(l + "\n")
		}
		if v.LocalText != "" {
			b.WriteString(a.wrap(v.LocalText))
		}
		b.WriteString("\n")
		summary.WriteString(reviewSummary(j, a.wrap(v.Diff+v.LocalText)))
	}
	localPreprompt := diff.Visible(t.project.LocalPreprompt)
	shown := func(approved ...string) map[string]any {
		return map[string]any{"approved": append([]string{}, approved...), "pending": views, "local_preprompt": localPreprompt}
	}
	if note := LocalPrepromptNote(localPreprompt); note != "" {
		b.WriteString(a.wrap(note) + "\n")
	}
	if len(pending) == 0 {
		return result{data: shown(), text: b.String() + "nothing to approve", verbatim: true}, nil
	}
	if *reviewed == "" && a.dispatched() {
		return result{}, &Error{Code: CodeUsage, Message: "a session started from the inbox approves only the version it was shown: pass --fingerprints with the prefix of the option", exit: ExitInvalid, data: shown()}
	}
	if *reviewed != "" {
		var current []string
		for _, v := range views {
			current = append(current, v.Fingerprint)
		}
		if !sameFingerprints(current, strings.Split(*reviewed, ",")) {
			return result{}, &Error{Code: CodeError, Message: "the jobs to approve changed since they were reviewed: review the diff again", exit: ExitError, data: shown()}
		}
	}
	if !*yes {
		if a.json || !a.IsTTY {
			return result{}, &Error{Code: CodeUsage, Message: fmt.Sprintf("%d job(s) to approve: review the diff and pass --yes", len(pending)), exit: ExitInvalid, data: shown()}
		}
		fmt.Fprint(a.Stdout, b.String()+summary.String())
		if !a.confirm(fmt.Sprintf("Approve %d job(s)?", len(pending))) {
			return result{}, failure(CodeError, "not approved")
		}
		b.Reset()
	}
	if err := approveJobs(store, pending, a.Now()); err != nil {
		return result{}, err
	}
	approved := make([]string, len(pending))
	for i, j := range pending {
		approved[i] = j.Key()
	}
	fmt.Fprintf(&b, "approved %s", strings.Join(approved, ", "))
	return result{data: shown(approved...), text: b.String(), verbatim: true}, nil
}

func reviewSummary(j *config.Job, shown string) string {
	precheck := "no precheck"
	if j.Precheck != "" {
		precheck = "a precheck of " + countLines(strings.TrimRight(j.Precheck, "\n"))
	}
	return fmt.Sprintf("%s: %s to review above, with %s\n", j.Key(), countLines(strings.TrimRight(shown, "\n")), precheck)
}

func countLines(text string) string {
	if n := strings.Count(text, "\n") + 1; n > 1 {
		return fmt.Sprintf("%d lines", n)
	}
	return "1 line"
}

func (a *App) refusedLocal(spec string) (*config.Project, error) {
	name, _ := splitTarget(spec)
	reg, err := a.registry()
	if err != nil || reg.Find(name) == nil {
		return nil, err
	}
	m, _ := a.loadMachine()
	p, _ := a.loadRecordingTracked(config.Loader{Machine: m, SkipIgnoreCheck: true}, name, reg.Find(name).Path)
	if p == nil {
		return nil, nil
	}
	st, err := a.readState()
	if err != nil || len(st.CheckLocal(p)) == 0 {
		return nil, err
	}
	return p, nil
}

func (a *App) approveLocalFile(p *config.Project, yes bool, reviewed string) (result, error) {
	view := approvalView{Job: p.Name + "/" + config.LocalFileName, First: true, Diff: diff.ApprovalLines("", p.LocalReview), Note: "git tracked this same content before, you may not have written it", Fingerprint: p.LocalReviewFingerprint()}
	data := map[string]any{"approved": []string{}, "pending": []approvalView{view}}
	text := fmt.Sprintf("--- %s\n%s\n%s\n", view.Job, view.Note, view.Diff)
	refuse := func(code string, exit int, message string) (result, error) {
		return result{text: a.wrap(text), verbatim: true}, &Error{Code: code, Message: message, exit: exit, data: data}
	}
	switch {
	case a.dispatched():
		return refuse(CodeUsage, ExitInvalid, "a session started from the inbox cannot accept a local file: the person runs ags approve in a terminal")
	case reviewed != "" && !sameFingerprints([]string{view.Fingerprint}, strings.Split(reviewed, ",")):
		return refuse(CodeError, ExitError, config.LocalFileName+" changed since it was reviewed: review it again")
	}
	if !yes {
		if !a.interactive() {
			return refuse(CodeUsage, ExitInvalid, config.LocalFileName+" to approve: read it and pass --yes")
		}
		fmt.Fprint(a.Stdout, a.wrap(text))
		if !a.confirm("Put this local file in service?") {
			return result{}, failure(CodeError, "not approved")
		}
		text = ""
	}
	store, err := a.store()
	if err != nil {
		return result{}, err
	}
	if err := store.Update(func(st *state.State) error {
		st.AcceptLocal(p)
		return nil
	}); err != nil {
		return result{}, err
	}
	data["approved"] = []string{view.Job}
	return result{data: data, text: text + "approved " + view.Job + ": ags approve " + p.Name + " again for its jobs", verbatim: true}, nil
}

const dispatchedSession = "NAVETTE_DISPATCHED"

func (a *App) dispatched() bool {
	return a.Getenv(dispatchedSession) != ""
}

func sameFingerprints(current, reviewed []string) bool {
	if len(current) != len(reviewed) {
		return false
	}
	for i, fingerprint := range current {
		if !strings.HasPrefix(fingerprint, reviewed[i]) {
			return false
		}
	}
	return true
}

func (a *App) newJob(args []string) (result, error) {
	f := newFlags("new")
	schedule := f.String("schedule", "", "")
	prompt := f.String("prompt", "", "")
	promptFile := f.String("prompt-file", "", "")
	command := f.String("command", "", "")
	precheck := f.String("precheck", "", "")
	catchUp := f.String("catch-up", "", "")
	local := f.Bool("local", false, "")
	if err := f.parse(args, 1, 1); err != nil {
		return result{}, err
	}
	if *schedule == "" || (*prompt == "") == (*promptFile == "") {
		return result{}, usageError("usage: ags %s", commands["new"].summary)
	}
	projectName, jobName := splitTarget(f.positional[0])
	if jobName == "" {
		return result{}, usageError("expected <project>/<job>, got %q", f.positional[0])
	}
	t, err := a.resolve(projectName, false)
	if err != nil {
		return result{}, err
	}
	t.jobName = jobName
	if t.project.Job(t.jobName) != nil {
		return result{}, failure(CodeError, "job %s/%s already exists", t.project.Name, t.jobName)
	}
	fields := []config.KV{{Key: "schedule", Value: *schedule}}
	for _, kv := range []config.KV{{Key: "prompt", Value: *prompt}, {Key: "prompt_file", Value: *promptFile}, {Key: "command", Value: *command}, {Key: "precheck", Value: *precheck}, {Key: "catch_up", Value: *catchUp}} {
		if kv.Value != "" {
			fields = append(fields, kv)
		}
	}
	file := t.project.SharedFile
	if *local {
		file = t.project.LocalFile
	}
	if err := a.readableState(); err != nil {
		return result{}, err
	}
	p, err := a.writeEdit(t, file, config.AddJob(t.jobName, fields))
	if err != nil {
		return result{}, err
	}
	job := p.Job(t.jobName)
	text := fmt.Sprintf("added %s to %s", job.Key(), file)
	store, err := a.store()
	if err != nil {
		return result{}, err
	}
	if *local && !a.dispatched() {
		if err := store.Update(func(st *state.State) error {
			st.ForgetApprovals(func(key string) bool { return key == job.Key() })
			return nil
		}); err != nil {
			return result{}, err
		}
	}
	st, err := store.Read()
	if err != nil {
		return result{}, err
	}
	if !st.Approved(job) {
		written := (*promptFile == "" || *local) && prepromptApproved(st, p, job)
		approve := written && !a.dispatched()
		if !written && a.interactive() {
			fmt.Fprintf(a.Stdout, "%s\n--- %s\n%s\n", text, job.Key(), a.wrap(diff.Visible(st.Review(job).After)))
			approve = a.confirm("Not all of it comes from this command. Approve it?")
			text = ""
		}
		switch {
		case !approve:
			text += "\nwaits for approval: ags approve " + job.Key()
		case written:
			text += ", approved since you wrote it"
		default:
			text += "approved " + job.Key()
		}
		if approve {
			if err := approveJobs(store, []*config.Job{job}, a.Now()); err != nil {
				return result{}, err
			}
			if st, err = store.Read(); err != nil {
				return result{}, err
			}
		}
	}
	return result{data: jobView(job, st, a.Now(), 3, a.Getenv("HOME")), text: text}, nil
}

func prepromptApproved(st *state.State, p *config.Project, written *config.Job) bool {
	return written.SharedPreprompt() == "" || slices.ContainsFunc(p.Jobs, func(j *config.Job) bool { return j != written && st.Approved(j) })
}

func (a *App) edit(args []string) (result, error) {
	f := newFlags("edit")
	if err := f.parse(args, 1, 1); err != nil {
		return result{}, err
	}
	t, err := a.resolve(f.positional[0], true)
	if err != nil {
		return result{}, err
	}
	if a.json || !a.IsTTY {
		return result{data: map[string]any{"file": t.job.File, "line": t.job.Line}, text: fmt.Sprintf("%s:%d", t.job.File, t.job.Line)}, nil
	}
	if err := OpenEditor(a.Getenv("EDITOR"), t.job.File, t.job.Line); err != nil {
		return result{}, err
	}
	return a.validate([]string{t.project.Dir})
}

func OpenEditor(editor, file string, line int) error {
	if editor == "" {
		editor = "vi"
	}
	parts := strings.Fields(editor)
	args := append(parts[1:], fmt.Sprintf("+%d", line), file)
	cmd := exec.Command(parts[0], args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

func (a *App) deleteJob(args []string) (result, error) {
	f := newFlags("delete")
	yes := f.Bool("yes", false, "")
	if err := f.parse(args, 1, 1); err != nil {
		return result{}, err
	}
	t, err := a.resolve(f.positional[0], true)
	if err != nil {
		return result{}, err
	}
	if !*yes && !a.confirm(fmt.Sprintf("Delete %s from %s?", t.job.Key(), t.job.File)) {
		return result{}, usageError("pass --yes to delete %s", t.job.Key())
	}
	if err := a.readableState(); err != nil {
		return result{}, err
	}
	edits := map[string]config.Edit{t.job.File: config.DeleteJob(t.job.Name)}
	if t.job.Origin == config.OriginShared && len(t.job.LocalOverrides) > 0 {
		edits[t.project.LocalFile] = config.DeleteJob(t.job.Name)
	}
	if _, err := a.writeEdits(t, edits, []string{t.job.File, t.project.LocalFile}); err != nil {
		return result{}, err
	}
	if err := a.forgetJobs(func(key string) bool { return key == t.job.Key() }); err != nil {
		return result{}, err
	}
	return result{data: map[string]any{"deleted": t.job.Key(), "file": t.job.File}, text: "deleted " + t.job.Key() + " from " + t.job.File}, nil
}

func plain(s string) string { return s }

func sgr(code string) func(string) string {
	return func(s string) string { return "\x1b[" + code + "m" + s + "\x1b[0m" }
}
