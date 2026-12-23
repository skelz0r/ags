package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/skelz0r/ags/internal/buildinfo"
	"github.com/skelz0r/ags/internal/config"
	"github.com/skelz0r/ags/internal/diff"
	"github.com/skelz0r/ags/internal/paths"
	"github.com/skelz0r/ags/internal/problem"
	"github.com/skelz0r/ags/internal/runner"
	"github.com/skelz0r/ags/internal/state"
)

const (
	TickInterval  = 30 * time.Second
	OnTime        = 2 * TickInterval
	WakeDelay     = 60 * time.Second
	MaxConcurrent = 4
	KeepAbsent    = 7 * 24 * time.Hour
	machineKey    = "@machine"
	registryKey   = "@registry"
	notedJobs     = 5

	projectRemoved = state.ReasonWithdrawn + ": project removed"
)

var ErrAlreadyRunning = errors.New("another ags daemon is running")

type Options struct {
	Paths    paths.Paths
	Notifier runner.Notifier
	Navette  NavettePoster
	Panes    PaneCloser
	Log      io.Writer
	Now      func() time.Time
}

type loadedProject struct {
	entry     config.Entry
	project   *config.Project
	signature string
	sources   []string
	err       string
	machine   *config.Machine
	deferred  bool
	unmarked  bool
}

type service struct {
	path    string
	project *config.Project
}

type savedOrigins struct {
	tick    time.Time
	shared  map[string]bool
	refused map[string][]string
}

type Daemon struct {
	saved         savedOrigins
	opts          Options
	store         *state.Store
	machine       *config.Machine
	machineSig    string
	projects      map[string]*loadedProject
	service       map[string]service
	holdUntil     time.Time
	machineError  string
	pendingErrors []loadError
	trackedLocal  map[string]string

	mu             sync.Mutex
	delivering     sync.Mutex
	running        map[string]*state.Run
	navetteBusy    bool
	panesBusy      bool
	navetteFailing bool
	navetteRetryAt time.Time
	halt           halt
	self           state.Daemon
	sem            chan struct{}
	wg             sync.WaitGroup
	ctx            context.Context
	cancel         context.CancelFunc
}

func New(opts Options) (*Daemon, error) {
	if opts.Log == nil {
		opts.Log = io.Discard
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	store, err := state.Open(opts.Paths)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	d := &Daemon{
		opts:     opts,
		store:    store,
		projects: map[string]*loadedProject{},
		running:  map[string]*state.Run{},
		sem:      make(chan struct{}, MaxConcurrent),
		ctx:      ctx,
		cancel:   cancel,
	}
	return d, d.recoverInterrupted()
}

func (d *Daemon) logf(format string, args ...any) {
	fmt.Fprintf(d.opts.Log, "%s %s\n", d.opts.Now().Format(time.RFC3339), diff.VisibleLine(fmt.Sprintf(format, args...)))
}

func (d *Daemon) recoverInterrupted() error {
	runs, err := d.store.ListRuns(state.Filter{Status: state.StatusRunning})
	if err != nil {
		return err
	}
	for _, r := range runs {
		if r.OwnerPID != os.Getpid() && r.OwnerAlive() {
			continue
		}
		now := d.opts.Now()
		r.Status, r.Reason, r.EndedAt = state.StatusFailed, state.ReasonInterrupted, &now
		if entries, err := os.ReadDir(d.store.StagedStateDir(r)); err == nil && len(entries) > 0 {
			r.StagedState = state.StagedDiscarded
		}
		d.store.SaveRun(r)
		d.logf("run %s of %s marked failed (interrupted)", r.ID, r.Key())
	}
	return nil
}

func (d *Daemon) Run(ctx context.Context) error {
	lock, err := os.OpenFile(d.opts.Paths.DaemonLock(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return ErrAlreadyRunning
	}
	started := d.opts.Now()
	d.self = describeSelf(started)
	d.store.Update(func(st *state.State) error {
		last := st.Daemon.LastTick
		st.Daemon = d.self
		st.Daemon.LastTick = last
		return nil
	})
	d.logf("daemon started, pid %d", os.Getpid())
	next := started
	for {
		now := d.opts.Now().Round(0)
		if !now.Before(next) {
			if err := d.Tick(now); err != nil {
				d.logf("tick: %v", err)
			}
			next = now.Truncate(TickInterval).Add(TickInterval)
		}
		select {
		case <-ctx.Done():
			d.logf("daemon stopping")
			d.Stop()
			return nil
		case <-time.After(time.Second):
		}
	}
}

func describeSelf(startedAt time.Time) state.Daemon {
	self := state.Daemon{PID: os.Getpid(), StartedAt: startedAt, Executable: buildinfo.Executable(), Revision: buildinfo.Revision(), Env: buildinfo.Env(os.Getenv)}
	self.BuiltAt = buildinfo.ModTime(self.Executable)
	return self
}

func (d *Daemon) Stop() {
	d.cancel()
	d.wg.Wait()
}

func (d *Daemon) Wait() {
	d.wg.Wait()
}

type decision struct {
	path    string
	project *config.Project
	job     *config.Job
	records []*state.Run
	start   *state.Run
	hold    bool
	notify  []note

	unapproved bool
	cause      string
}

type note struct{ event, title, message string }

func (d *Daemon) Tick(now time.Time) error {
	d.reload()
	var reloadNotes []note
	var decisions []*decision
	var saved savedOrigins
	err := d.store.Update(func(st *state.State) error {
		last := st.Daemon.LastTick
		if d.self.StartedAt.IsZero() {
			st.Daemon.PID = os.Getpid()
		} else if !st.Daemon.StartedAt.Equal(d.self.StartedAt) {
			st.Daemon = d.self
		}
		st.Daemon.LastTick = now
		d.recordConfigErrors(st, now, &reloadNotes)
		d.restoreLost(st, last)
		d.recordOrigins(st)
		saved = savedOrigins{tick: now, shared: maps.Clone(st.SharedJobs), refused: maps.Clone(st.RefusedLocal)}
		if !last.IsZero() && now.Sub(last) > OnTime {
			d.holdUntil = now.Add(WakeDelay)
			d.logf("wake after %s, firing waits until %s", now.Sub(last).Round(time.Second), d.holdUntil.Format(time.RFC3339))
		}
		if now.Before(d.holdUntil) {
			return nil
		}
		decisions = d.decide(st, now)
		d.reserve(decisions)
		if now.Sub(st.LastPrune) > 24*time.Hour {
			st.LastPrune = now
			go d.store.Prune(state.KeepPerJob)
		}
		return nil
	})
	if err != nil {
		d.release(decisions, err)
		d.reportHalt(err, now)
		return err
	}
	for _, lp := range d.projects {
		lp.unmarked = false
	}
	d.saved = saved
	d.endHalt(now)
	notes := reloadNotes
	for _, dec := range decisions {
		for _, r := range dec.records {
			entry, err := d.store.Record(r)
			if err != nil {
				d.logf("%s: cannot record %s entry: %v", r.Key(), r.Status, err)
			}
			if entry == r {
				d.logf("%s %s: %s %s", r.Key(), r.ScheduledFor.Format(time.RFC3339), r.Status, r.Reason)
			}
		}
		notes = append(notes, dec.notify...)
		if dec.start != nil {
			d.start(dec)
		}
	}
	d.deliver(append(notes, approvalNotes(decisions)...))
	d.reconcileNavette(now)
	d.closePanes(now)
	return nil
}

func (d *Daemon) deliver(notes []note) {
	if len(notes) == 0 {
		return
	}
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		d.delivering.Lock()
		defer d.delivering.Unlock()
		for _, n := range notes {
			d.notify(n)
		}
	}()
}

func approvalNotes(decisions []*decision) []note {
	var projects []string
	jobs, causes := map[string][]string{}, map[string]string{}
	for _, dec := range decisions {
		if !dec.unapproved {
			continue
		}
		if name := dec.project.Name; len(jobs[name]) == 0 {
			projects = append(projects, name)
		}
		jobs[dec.project.Name] = append(jobs[dec.project.Name], dec.job.Name)
		causes[dec.project.Name] = cmp.Or(dec.cause, "its prompt, precheck, command or approved files changed")
	}
	var notes []note
	for _, project := range projects {
		names := jobs[project]
		if len(names) == 1 {
			key := project + "/" + names[0]
			notes = append(notes, note{"unapproved", "ags: " + key + " needs approval",
				causes[project] + ": run ags approve " + key})
			continue
		}
		listed := strings.Join(names[:min(len(names), notedJobs)], ", ")
		if more := len(names) - notedJobs; more > 0 {
			listed += fmt.Sprintf(" and %d more", more)
		}
		notes = append(notes, note{"unapproved", fmt.Sprintf("ags: %d jobs of %s need approval", len(names), project),
			listed + ": run ags approve " + project})
	}
	return notes
}

func (d *Daemon) notify(n note) {
	if d.opts.Notifier != nil {
		d.opts.Notifier.Notify(n.event, n.title, n.message)
	}
}

func (d *Daemon) decide(st *state.State, now time.Time) []*decision {
	var out []*decision
	d.forgetLongAbsent(st, now)
	known := map[string]bool{}
	for _, name := range d.projectNames() {
		lp := d.projects[name]
		if lp.project == nil {
			for key := range st.Cursors {
				if strings.HasPrefix(key, name+"/") {
					known[key] = true
				}
			}
			continue
		}
		for _, job := range lp.project.Jobs {
			known[job.Key()] = true
			delete(st.AbsentSince, job.Key())
			if dec := d.decideJob(st, lp.project, job, now); dec != nil {
				dec.path = lp.entry.Path
				out = append(out, dec)
			}
		}
	}
	d.markAbsent(st, known, now)
	return out
}

func registryBroken(st *state.State) bool {
	_, broken := st.ConfigErrors[registryKey]
	return broken
}

func (d *Daemon) forgetLongAbsent(st *state.State, now time.Time) {
	for key, since := range st.AbsentSince {
		project, _, _ := strings.Cut(key, "/")
		lp := d.projects[project]
		unreadable := registryBroken(st) || lp != nil && (lp.project == nil || lp.err != "")
		if unreadable {
			st.AbsentSince[key] = now
			continue
		}
		if now.Sub(since) <= KeepAbsent {
			continue
		}
		st.ForgetCursor(key)
		d.logf("%s: absent since %s, cursor forgotten", key, since.Format(time.RFC3339))
	}
}

func (d *Daemon) markAbsent(st *state.State, known map[string]bool, now time.Time) {
	if registryBroken(st) {
		return
	}
	for key := range st.Cursors {
		if _, marked := st.AbsentSince[key]; marked || known[key] {
			continue
		}
		st.AbsentSince[key] = now
		delete(st.Unavailable, key)
		d.logf("%s: no longer in the config, its cursor is kept %s in case it comes back", key, config.FormatDuration(KeepAbsent))
	}
}

func (d *Daemon) decideJob(st *state.State, p *config.Project, j *config.Job, now time.Time) *decision {
	key := j.Key()
	cursor, ok := st.Cursors[key]
	previous, recorded := st.CursorSchedules[key]
	st.CursorSchedules[key] = j.Schedule.String()
	if !ok {
		st.Cursors[key] = now
		d.logf("%s: new job, first occurrence %s", key, j.Schedule.Next(now).Format(time.RFC3339))
		return nil
	}
	if recorded && previous != j.Schedule.String() {
		st.Cursors[key] = now
		d.logf("%s: schedule changed from %q to %q, first occurrence %s", key, previous, j.Schedule.String(), j.Schedule.Next(now).Format(time.RFC3339))
		return nil
	}
	due, ok := j.Schedule.Due(cursor, now)
	if !ok {
		return nil
	}
	st.Cursors[key] = due.Latest
	dec := &decision{project: p, job: j}
	record := func(status, reason string, scheduled time.Time) *state.Run {
		r := runner.NewRun(p, j, "", scheduled, now)
		r.Status, r.Reason, r.StartedAt, r.EndedAt = status, reason, nil, nil
		r.Command = ""
		dec.records = append(dec.records, r)
		return r
	}
	if !j.Enabled {
		record(state.StatusSkipped, state.ReasonPaused, due.Latest)
		return dec
	}
	late := now.Sub(due.Latest)
	latestMissed := late > OnTime && (j.CatchUpNever || late > j.CatchUp)
	missedCount := due.Earlier
	if latestMissed {
		missedCount++
	}
	if missedCount > 0 {
		r := record(state.StatusMissed, "", due.First)
		r.MissedCount = missedCount
		r.LateBySeconds = int64(now.Sub(due.First) / time.Second)
		last := due.BeforeLatest
		if latestMissed {
			last = due.Latest
		}
		r.MissedLast = &last
		dec.notify = append(dec.notify, note{state.StatusMissed, "ags: " + key + " missed",
			fmt.Sprintf("%d occurrence(s) missed, the last at %s", missedCount, last.In(p.Location).Format("Mon 02 Jan 15:04"))})
	}
	if latestMissed {
		return dec
	}
	trigger := state.TriggerSchedule
	if late > OnTime {
		trigger = state.TriggerCatchUp
	}
	if d.machine.Commands[j.CommandName] == nil {
		r := record(state.StatusSkipped, unknownCommand(j), due.Latest)
		r.Trigger = trigger
		return dec
	}
	if !st.Approved(j) {
		r := record(state.StatusSkipped, state.ReasonUnapproved, due.Latest)
		r.Trigger = trigger
		review := st.Review(j)
		if st.Notified["unapproved:"+key] != review.Fingerprint {
			st.Notified["unapproved:"+key] = review.Fingerprint
			dec.unapproved, dec.cause = true, review.Note
		}
		return dec
	}
	delete(st.Notified, "unapproved:"+key)
	if d.isRunning(j) {
		r := record(state.StatusSkipped, state.ReasonOverlap, due.Latest)
		r.Trigger = trigger
		return dec
	}
	dec.start = runner.NewRun(p, j, trigger, due.Latest, now)
	dec.hold = d.circuitOpen(st, j, now)
	return dec
}

func (d *Daemon) circuitOpen(st *state.State, j *config.Job, now time.Time) bool {
	if !problem.Breakable(j) {
		return false
	}
	key := j.Key()
	c := st.Circuits[key]
	if c != nil && c.Open {
		return true
	}
	count := problem.HandoffsCounted(st.Handoffs[key], c, now)
	ceiling := problem.HandoffCeiling(j, st.Handoffs[key], c, now)
	if count < ceiling {
		return false
	}
	if c == nil {
		c = &state.Circuit{}
		st.Circuits[key] = c
	}
	c.Open, c.OpenedAt, c.Ceiling, c.Count = true, now, ceiling, count
	d.logf("%s: circuit open after %d hand-offs in 24h (ceiling %d): the precheck still runs, nothing is handed off until ags resume %s", key, count, ceiling, key)
	return true
}

func (d *Daemon) isRunning(j *config.Job) bool {
	d.mu.Lock()
	_, mine := d.running[j.Key()]
	d.mu.Unlock()
	if mine {
		return true
	}
	runs, _ := d.store.ListRuns(state.Filter{Project: j.Project, Job: j.Name, Status: state.StatusRunning})
	for _, r := range runs {
		if r.OwnerPID != os.Getpid() && r.OwnerAlive() {
			return true
		}
	}
	return false
}

func (d *Daemon) reserve(decisions []*decision) {
	for _, dec := range decisions {
		if dec.start == nil {
			continue
		}
		if err := d.store.SaveRun(dec.start); err != nil {
			d.logf("%s: cannot record run: %v", dec.start.Key(), err)
			dec.notify = append(dec.notify, note{state.StatusFailed, "ags: " + dec.start.Key() + " did not run", "its run cannot be recorded: " + err.Error()})
			dec.start = nil
			continue
		}
		d.mu.Lock()
		d.running[dec.start.Key()] = dec.start
		d.mu.Unlock()
	}
}

func (d *Daemon) release(decisions []*decision, cause error) {
	for _, dec := range decisions {
		if dec.start == nil {
			continue
		}
		d.mu.Lock()
		delete(d.running, dec.start.Key())
		d.mu.Unlock()
		now := d.opts.Now()
		dec.start.Status, dec.start.Reason, dec.start.EndedAt = state.StatusFailed, "state not saved: "+cause.Error(), &now
		d.store.SaveRun(dec.start)
	}
}

func (d *Daemon) start(dec *decision) {
	run := dec.start
	rn := &runner.Runner{Store: d.store, Machine: d.machine, Notifier: d.opts.Notifier, Now: d.opts.Now}
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		defer func() {
			d.mu.Lock()
			delete(d.running, run.Key())
			d.mu.Unlock()
		}()
		select {
		case d.sem <- struct{}{}:
		case <-d.ctx.Done():
			now := d.opts.Now()
			run.Status, run.Reason, run.EndedAt = state.StatusFailed, state.ReasonInterrupted, &now
			d.store.SaveRun(run)
			return
		}
		defer func() { <-d.sem }()
		d.logf("%s", run.StartedLog())
		result := rn.Execute(d.ctx, runner.Request{Project: dec.project, Job: dec.job, Run: run, Hold: dec.hold, Refresh: func() runner.Standing { return d.standing(dec) }})
		if result == run {
			d.logf("%s", run.EndedLog())
		}
	}()
}

func (d *Daemon) standing(dec *decision) runner.Standing {
	d.mu.Lock()
	service, machine := d.service[dec.project.Name], d.machine
	d.mu.Unlock()
	if refusal := withdrawn(service.project, dec.job.Name); service.path != dec.path || refusal != "" {
		return runner.Standing{Refusal: cmp.Or(refusal, projectRemoved)}
	}
	if reg, err := config.LoadRegistry(d.opts.Paths.Registry()); err == nil {
		if !slices.Contains(reg.Projects, config.Entry{Name: dec.project.Name, Path: dec.path}) {
			return runner.Standing{Refusal: projectRemoved}
		}
	}
	if m, issues := config.LoadMachine(d.opts.Paths.MachineConfig()); len(issues) == 0 {
		machine = m
	}
	project := config.Loader{Machine: machine}.Restrict(dec.project)
	if refusal := withdrawn(project, dec.job.Name); refusal != "" {
		return runner.Standing{Refusal: refusal}
	}
	job := project.Job(dec.job.Name)
	if machine.Commands[job.CommandName] == nil {
		return runner.Standing{Refusal: unknownCommand(job)}
	}
	return runner.Standing{Machine: machine, Project: project, Job: job}
}

func withdrawn(p *config.Project, name string) string {
	if p == nil {
		return projectRemoved
	}
	switch job := p.Job(name); {
	case job == nil:
		return state.ReasonWithdrawn + ": job removed"
	case !job.Enabled:
		return state.ReasonPaused
	}
	return ""
}

func unknownCommand(j *config.Job) string {
	return fmt.Sprintf("%s: %q", state.ReasonNoCommand, j.CommandName)
}

func (d *Daemon) projectNames() []string {
	names := make([]string, 0, len(d.projects))
	for name := range d.projects {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
