package daemon

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/skelz0r/ags/internal/config"
	"github.com/skelz0r/ags/internal/diff"
	"github.com/skelz0r/ags/internal/notify"
	"github.com/skelz0r/ags/internal/problem"
	"github.com/skelz0r/ags/internal/state"
)

const (
	NavetteRepostEvery = time.Hour
	NavetteRetryAfter  = 5 * time.Minute
	navetteLookBack    = 30
	healthLookBack     = 100
	navetteWaiting     = "waiting"
	navetteUnread      = "unread"
	navetteDone        = "done"
	eventInvalid       = "invalid"
	eventUnapproved    = "unapproved"
	eventNoReport      = problem.NoReport
	eventHealth        = "health"
	eventBlocked       = problem.Blocked
	approvalSuffix     = "@approval"
	navetteHealthKey   = "ags:machine:@health"
	timeLayout         = "Mon 02 Jan 15:04"
	approvalContext    = 3
	approvalDiffMax    = 20000
)

type NavettePoster interface {
	Post(ctx context.Context, item notify.NavetteItem) error
}

type navetteCondition struct {
	event   string
	item    notify.NavetteItem
	sig     string
	since   time.Time
	actions []state.NavetteAction
	notice  bool
}

type navettePost struct {
	item   notify.NavetteItem
	record *state.NavetteItem
	prev   state.NavetteItem
	notice bool
}

func (d *Daemon) reconcileNavette(now time.Time) {
	if d.opts.Navette == nil || d.machine == nil || !d.machine.HasChannel(config.ChannelNavette) || now.Before(d.holdUntil) {
		return
	}
	d.mu.Lock()
	idle := !d.navetteBusy && !now.Before(d.navetteRetryAt)
	if idle {
		d.navetteBusy = true
	}
	d.mu.Unlock()
	if !idle {
		return
	}
	posts := d.navettePosts(now)
	if len(posts) == 0 {
		d.mu.Lock()
		d.navetteBusy = false
		d.mu.Unlock()
		return
	}
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		defer func() {
			d.mu.Lock()
			d.navetteBusy = false
			d.mu.Unlock()
		}()
		d.sendNavette(posts, now)
	}()
}

func (d *Daemon) sendNavette(posts []navettePost, now time.Time) {
	for _, p := range posts {
		sent, err := d.postNavette(&p)
		var refused *notify.RefusedError
		if errors.As(err, &refused) {
			d.refuseNavette(p, refused.Reason, now)
			continue
		}
		if err != nil {
			d.mu.Lock()
			d.navetteRetryAt = now.Add(NavetteRetryAfter)
			first := !d.navetteFailing
			d.navetteFailing = true
			d.mu.Unlock()
			if first {
				d.logf("navette: %s not posted, retrying every %s: %v", p.item.Key, config.FormatDuration(NavetteRetryAfter), err)
			}
			return
		}
		if sent {
			d.mu.Lock()
			recovered := d.navetteFailing
			d.navetteFailing = false
			d.mu.Unlock()
			if recovered {
				d.logf("navette: posting again")
			}
		}
		d.store.Update(func(st *state.State) error {
			delete(st.NavetteRefused, p.item.Key)
			if p.record != nil {
				st.Navette[p.item.Key] = *p.record
			} else {
				delete(st.Navette, p.item.Key)
			}
			return nil
		})
		if sent {
			d.logf("navette: %s posted %s", p.item.Key, p.item.Status)
		}
	}
}

func (d *Daemon) postNavette(p *navettePost) (sent bool, err error) {
	err = d.opts.Navette.Post(d.ctx, p.item)
	var refused *notify.RefusedError
	if p.item.Target == "" || !errors.As(err, &refused) {
		return err == nil, err
	}
	bare := p.item
	bare.Target, bare.Options = "", nil
	bare.Description = strings.TrimSuffix(bare.Description, "\n\n"+dispatchedHint) + "\n\n" + withoutButtons(refused.Reason)
	alreadyBare := p.prev.Description != "" && len(p.prev.Actions) == 0 && p.prev.Signature == p.record.Signature && p.prev.Status == p.record.Status
	p.record.Actions = nil
	if alreadyBare && (p.notice || p.prev.Description == bare.Description) {
		p.record.Description = p.prev.Description
		return false, nil
	}
	if err := d.opts.Navette.Post(d.ctx, bare); err != nil {
		return false, err
	}
	p.record.Description = bare.Description
	d.logf("navette: %s posted without its actions: %v", p.item.Key, refused)
	return true, nil
}

func withoutButtons(reason string) string {
	return "Cet item est sans bouton, navette les a refusés : " + inlineCode(reason) + ". Ce que le texte propose depuis l'inbox se fait devant le Mac."
}

func (d *Daemon) refuseNavette(p navettePost, reason string, now time.Time) {
	refusal := state.NavetteRefusal{Signature: p.signature(), Status: p.item.Status, Reason: reason, Since: now, TriedAt: now}
	known := false
	d.store.Update(func(st *state.State) error {
		if prev, ok := st.NavetteRefused[p.item.Key]; ok {
			refusal.Since, known = prev.Since, prev.Reason == reason
		}
		st.NavetteRefused[p.item.Key] = refusal
		return nil
	})
	if !known {
		d.logf("navette: %s refused, retrying every %s: %s", p.item.Key, config.FormatDuration(NavetteRepostEvery), reason)
	}
}

func (p navettePost) signature() string {
	if p.record == nil {
		return ""
	}
	return p.record.Signature
}

func (d *Daemon) forgetNavetteRefusals(st *state.State, open map[string]navetteCondition) {
	var gone []string
	for key := range st.NavetteRefused {
		_, isOpen := open[key]
		if _, posted := st.Navette[key]; !isOpen && !posted {
			gone = append(gone, key)
		}
	}
	if len(gone) == 0 {
		return
	}
	d.store.Update(func(st *state.State) error {
		for _, key := range gone {
			delete(st.NavetteRefused, key)
		}
		return nil
	})
}

func (d *Daemon) navettePosts(now time.Time) []navettePost {
	st, err := d.store.Read()
	if err != nil {
		return nil
	}
	open, kept := d.navetteConditions(st, now)
	d.forgetNavetteRefusals(st, open)
	var posts []navettePost
	for key, c := range open {
		if c.item.Target != "" {
			c.item.Description += "\n\n" + dispatchedHint
		}
		prev, posted := st.Navette[key]
		same := prev.Description == c.item.Description && slices.Equal(prev.Actions, c.actions)
		archivable := c.notice && prev.Description != "" && slices.EqualFunc(prev.Actions, c.actions, sameButRun)
		if posted && prev.Signature == c.sig && prev.Status == c.item.Status && (same || archivable || now.Sub(prev.PostedAt) < NavetteRepostEvery) {
			continue
		}
		posts = append(posts, navettePost{item: c.item, prev: prev, notice: c.notice, record: &state.NavetteItem{
			Title: c.item.Title, Dir: c.item.Dir, Signature: c.sig, Status: c.item.Status, Since: c.since, Description: c.item.Description, PostedAt: now, Actions: c.actions,
		}})
	}
	for key, prev := range st.Navette {
		if _, ok := open[key]; ok || kept[key] {
			continue
		}
		posts = append(posts, navettePost{item: notify.NavetteItem{
			Key: key, Dir: prev.Dir, Title: prev.Title, Status: navetteDone, Description: d.resolution(st, key, prev, now),
		}})
	}
	posts = slices.DeleteFunc(posts, func(p navettePost) bool {
		refused, ok := st.NavetteRefused[p.item.Key]
		return ok && refused.Signature == p.signature() && refused.Status == p.item.Status && now.Sub(refused.TriedAt) < NavetteRepostEvery
	})
	sort.Slice(posts, func(i, j int) bool { return posts[i].item.Key < posts[j].item.Key })
	return posts
}

func (d *Daemon) navetteConditions(st *state.State, now time.Time) (open map[string]navetteCondition, kept map[string]bool) {
	open, kept = map[string]navetteCondition{}, map[string]bool{}
	on := func(event string) bool { return d.machine.Notifies(config.ChannelNavette, event) }
	if on(eventInvalid) {
		for source, e := range st.ConfigErrors {
			c := d.configCondition(source, e)
			open[c.item.Key] = c
		}
	}
	if on(eventHealth) {
		if c, ok := machineHealthCondition(st); ok {
			open[c.item.Key] = c
		}
	}
	if _, broken := st.ConfigErrors[registryKey]; broken {
		for key := range st.Navette {
			kept[key] = key != navetteConfigKey(machineKey) && key != navetteConfigKey(registryKey)
		}
	}
	for _, name := range d.projectNames() {
		lp := d.projects[name]
		if lp.project == nil {
			for key := range st.Navette {
				if strings.HasPrefix(key, navettePrefix(name)) {
					kept[key] = true
				}
			}
			continue
		}
		for _, j := range lp.project.Jobs {
			if c, ok := approvalCondition(st, lp.project, j, on); ok {
				open[c.item.Key] = c
			}
			if c, ok := d.jobCondition(st, lp.project, j, now, on); ok {
				open[c.item.Key] = c
			}
		}
	}
	return open, kept
}

func sameButRun(a, b state.NavetteAction) bool {
	a.Run, b.Run = "", ""
	return a == b
}

func navettePrefix(project string) string { return "ags:" + project + ":" }

func navetteConfigKey(source string) string {
	switch source {
	case machineKey:
		return "ags:machine:@config"
	case registryKey:
		return "ags:registry:@config"
	}
	return navettePrefix(source) + "@config"
}

func (d *Daemon) configCondition(source string, e state.ConfigError) navetteCondition {
	dir := ""
	label := strings.TrimPrefix(source, "@")
	if lp := d.projects[source]; lp != nil {
		dir = lp.entry.Path
	}
	return navetteCondition{
		event: eventInvalid,
		sig:   eventInvalid + ":" + e.Message,
		item: notify.NavetteItem{
			Key:    navetteConfigKey(source),
			Dir:    dir,
			Title:  "ags: invalid config for " + label,
			Status: navetteWaiting,
			Description: fmt.Sprintf("%s\n\nSince %s. Fix the file: `ags validate` shows every error, the daemon keeps the last valid version meanwhile.",
				inlineCode(shorten(firstLine(e.Message), configErrorShown)), e.Since.Local().Format(timeLayout)),
		},
	}
}

func navetteApprovalKey(p *config.Project, j *config.Job) string {
	return navettePrefix(p.Name) + j.Name + approvalSuffix
}

func approvalCondition(st *state.State, p *config.Project, j *config.Job, on func(string) bool) (navetteCondition, bool) {
	if !j.Enabled || st.Approved(j) || !on(eventUnapproved) {
		return navetteCondition{}, false
	}
	item := notify.NavetteItem{Key: navetteApprovalKey(p, j), Dir: p.Dir, Title: j.Key() + " needs approval", Status: navetteWaiting}
	var complete bool
	item.Description, complete = approvalDescription(st, j)
	var actions []state.NavetteAction
	if j.Shared() || complete {
		item.Target, item.Options, actions = approvalActions(p, j, st.Review(j).Fingerprint, complete)
	}
	return navetteCondition{event: eventUnapproved, item: item, sig: strings.Join(append([]string{eventUnapproved, st.Review(j).Fingerprint}, j.ApprovedFieldsReplaced()...), ":"), actions: actions}, true
}

func (d *Daemon) jobCondition(st *state.State, p *config.Project, j *config.Job, now time.Time, on func(string) bool) (navetteCondition, bool) {
	if !j.Enabled {
		return navetteCondition{}, false
	}
	item := notify.NavetteItem{Key: navettePrefix(p.Name) + j.Name, Dir: p.Dir}
	prev, posted := st.Navette[item.Key]
	recent := d.store.RecentRuns(p.Name, j.Name, healthLookBack)
	ordered := problem.Of(d.store, d.machine, recent, now).Runs()
	job := problem.Of(d.store, d.machine, ordered[:min(len(ordered), navetteLookBack)], now)
	full := len(job.Runs()) == navetteLookBack
	byKind := map[string]problem.Problem{}
	for _, pb := range job.Series() {
		if !reportKinds[pb.Kind] {
			byKind[pb.Kind] = pb
		}
	}
	for _, pb := range problem.Of(d.store, d.machine, recent, now).With(j, st.Handoffs[j.Key()]).WithCircuit(st.Circuits[j.Key()]).Health() {
		byKind[pb.Kind] = pb
	}
	for _, pb := range d.reportProblems(st, p, j, recent, now) {
		byKind[pb.Kind] = pb
	}
	for _, kind := range navetteKinds {
		if kind != problem.CircuitOpen && !on(eventOf(kind)) && !(healthKinds[kind] && on(eventHealth)) {
			continue
		}
		if reportKinds[kind] {
			if pb, found := byKind[kind]; found {
				return reportCondition(p, j, item, pb), true
			}
			continue
		}
		if healthKinds[kind] {
			if pb, found := byKind[kind]; found {
				if _, held := st.Held(j.Key(), kind, now, pb.Last); held {
					continue
				}
				return healthCondition(p, j, item, pb), true
			}
			continue
		}
		if kind == problem.NoReport {
			if c, ok := d.noReportCondition(p, item, job, prev); ok {
				return c, true
			}
			continue
		}
		pb, found := byKind[kind]
		if !found {
			continue
		}
		sameEvent := posted && strings.HasPrefix(prev.Signature, kind+":")
		if !sameEvent && !pb.Recent(now) {
			continue
		}
		return seriesCondition(p, j, item, pb, pb.ToEnd && full, prev, sameEvent), true
	}
	return navetteCondition{}, false
}

var (
	navetteKinds = []string{problem.CircuitOpen, problem.PrecheckError, problem.Failed, problem.Blocked, problem.AgentFailed, problem.NoReport, problem.Loop, problem.PrecheckFlaky,
		problem.Missed, problem.SkipWarnings, problem.SilentSkip, problem.SlowPrecheck, problem.Unproductive}
	healthKinds = map[string]bool{problem.CircuitOpen: true, problem.Loop: true, problem.PrecheckFlaky: true,
		problem.SkipWarnings: true, problem.SilentSkip: true, problem.SlowPrecheck: true, problem.Unproductive: true}
	reportKinds = map[string]bool{problem.Blocked: true, problem.AgentFailed: true}
)

func eventOf(kind string) string {
	if kind == problem.AgentFailed {
		return problem.Failed
	}
	return kind
}

func (d *Daemon) reportProblems(st *state.State, p *config.Project, j *config.Job, recent []*state.Run, now time.Time) []problem.Problem {
	runs := recent
	if !problem.Of(d.store, d.machine, recent, now).Settled() && len(recent) == healthLookBack {
		runs = d.store.RecentRuns(p.Name, j.Name, math.MaxInt)
	}
	var found []problem.Problem
	for _, pb := range problem.Of(d.store, d.machine, runs, now).With(j, st.Handoffs[j.Key()]).WithCircuit(st.Circuits[j.Key()]).Listed(j.Key(), st) {
		if !reportKinds[pb.Kind] {
			continue
		}
		if h, held := st.Held(j.Key(), pb.Kind, now, pb.Last); held && h.Kind == state.HoldSnoozed {
			continue
		}
		found = append(found, pb)
	}
	return found
}

func reportCondition(p *config.Project, j *config.Job, item notify.NavetteItem, pb problem.Problem) navetteCondition {
	r := pb.Latest()
	key := strings.Replace(strings.TrimPrefix(item.Key, "ags:"), ":", "/", 1)
	at := pb.Last.In(p.Location).Format(timeLayout)
	var b strings.Builder
	if pb.Kind == problem.Blocked {
		item.Title = key + " : bloqué, l'agent attend ta décision"
		fmt.Fprintf(&b, "L'agent du run du %s a rapporté `blocked` : il attend quelqu'un pour continuer.", at)
	} else {
		item.Title = key + " : l'agent a échoué"
		fmt.Fprintf(&b, "L'agent du run du %s a rapporté un échec.", at)
	}
	if summary := strings.TrimSpace(r.Report.Summary); summary != "" {
		fmt.Fprintf(&b, "\n\n**Son rapport** : %s", inlineCode(summary))
	}
	if r.Report.Ref != "" {
		fmt.Fprintf(&b, "\n\nLien : %s", linkable(r.Report.Ref))
	}
	var actions []state.NavetteAction
	item.Target, item.Options, actions = repairActions(p, j, r, state.ActionAnswer)
	fmt.Fprintf(&b, "\n\n**À faire** : %s", reportTodo(key, item.Target, pb.Kind))
	fmt.Fprintf(&b, "\n\nLes prechecks sans rien à faire ne changent rien : cet item reste ouvert tant qu'`ags attention` le liste, jusqu'à un nouveau rapport qui n'attend rien, sur ce run ou un plus récent, ou 7 jours après celui-ci.\n\nDétails : `ags show %s`.", r.ID)
	item.Status, item.Description = navetteWaiting, b.String()
	return navetteCondition{event: pb.Kind, item: item, sig: fmt.Sprintf("%s:%s:%d", pb.Kind, r.ID, pb.Last.Unix()), since: pb.Since, actions: actions}
}

func reportTodo(key, target, kind string) string {
	todo, answer := "lève ce qui le bloque", "réponds à l'agent en texte libre"
	if kind == problem.AgentFailed {
		todo, answer = "corrige ce qui l'a fait échouer", "dis en texte libre comment continuer"
	}
	if target == "" {
		return fmt.Sprintf("%s, puis relance avec `ags run %s`.", todo, key)
	}
	return fmt.Sprintf("%s : une session neuve lit ce rapport et suit ta réponse. Ou %s toi-même, puis « %s » (`ags run %s`) : le job repart de son precheck, qui peut ne plus retrouver ce travail ; s'il ne trouve rien, cet item revient tel quel. « %s » lance une session qui cherche la cause et la corrige, un changement du job repassant par son approbation.",
		answer, todo, rerunOption, key, diagnoseOption)
}

const dispatchedHint = "Session lancée par une option de cet item : charge le skill `ags-config` et passe l'action à `ags action`, sans rien lancer d'autre ; n'archive pas l'item et ne ferme pas le tab, ags s'en charge."

const (
	approveOptionPrefix = "Approuver ce diff"
	iterateOption       = "Itérer"
	dispatchDirMax      = 180
)

func approvalActions(p *config.Project, j *config.Job, fingerprint string, complete bool) (string, []string, []state.NavetteAction) {
	action := func(label, kind string) state.NavetteAction {
		return state.NavetteAction{Label: label, Kind: kind, Job: j.Key(), Fingerprint: fingerprint}
	}
	var actions []state.NavetteAction
	if j.Shared() {
		actions = []state.NavetteAction{action(iterateOption, state.ActionIterate), action("", state.ActionIterate)}
	}
	if complete {
		actions = append([]state.NavetteAction{action(fmt.Sprintf("%s (%s)", approveOptionPrefix, pinned(fingerprint)), state.ActionApprove)}, actions...)
	}
	return dispatchActions(p, actions)
}

func dispatchActions(p *config.Project, actions []state.NavetteAction) (string, []string, []state.NavetteAction) {
	dir, err := filepath.Abs(p.Dir)
	if err != nil || p.Dir == "" || !dispatchable(dir) {
		return "", nil, nil
	}
	var options []string
	for _, a := range actions {
		if a.Label != "" {
			options = append(options, a.Label)
		}
	}
	return "dispatch:" + dir, options, actions
}

func pinned(fingerprint string) string {
	return fingerprint[:config.PinnedFingerprint]
}

func dispatchable(dir string) bool {
	return utf8.RuneCountInString(dir) <= dispatchDirMax && !strings.ContainsFunc(dir, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

func approvalDescription(st *state.State, j *config.Job) (string, bool) {
	var b strings.Builder
	approve := "`ags approve " + j.Key() + "`"
	review := st.Review(j)
	if review.Private {
		b.WriteString("It is " + review.Note + ". It does not run meanwhile: " + approve + " shows it and approves it, on the Mac only since a local file is never sent here.")
		return b.String(), false
	}
	if review.Note != "" {
		b.WriteString("This " + review.Note + ". It does not run until you approve that preprompt: " + approve + " shows it and approves it.")
	} else if !review.First {
		b.WriteString("Its prompt, precheck, command or approved files changed since you approved it, it does not run meanwhile: " + approve + " shows the diff and approves it.")
	} else {
		b.WriteString("Never approved, it does not run meanwhile: " + approve + " shows the diff and approves it.")
	}
	if replaced := j.ApprovedFieldsReplaced(); len(replaced) > 0 {
		fmt.Fprintf(&b, "\n\n`%s` replaces its `%s` on this Mac, so what runs is not all in this diff: %s shows it.", config.LocalFileName, strings.Join(replaced, "`, `"), approve)
	}
	compare := diff.ApprovalHunks
	if !j.Shared() {
		compare = diff.Hunks
	}
	hunks := compare(review.Before, review.After, approvalContext)
	truncated := len(hunks) > approvalDiffMax
	if truncated {
		hunks = hunks[:strings.LastIndex(hunks[:approvalDiffMax], "\n")+1]
	}
	if hunks != "" {
		fence := codeFence(hunks)
		fmt.Fprintf(&b, "\n\n%sdiff\n%s%s", fence, hunks, fence)
	}
	if truncated {
		b.WriteString("\n\nDiff truncated: " + approve + " shows all of it.")
	}
	b.WriteString("\n\n" + actionsHelp(j, truncated))
	return b.String(), !truncated
}

func actionsHelp(j *config.Job, truncated bool) string {
	if !j.Shared() {
		if truncated {
			return "Depuis l'inbox : le diff est tronqué, il s'approuve devant le Mac."
		}
		return "Depuis l'inbox : « " + approveOptionPrefix + " » lance une session qui approuve ce préprompt pour ce job."
	}
	iterate := "« " + iterateOption + " » avec un texte libre lance une session dans le projet qui modifie le prompt, le precheck, la commande ou les fichiers approuvés du job ; cet item revient alors avec le nouveau diff, sans être archivé entre-temps."
	if truncated {
		return "Depuis l'inbox : le diff est tronqué, il s'approuve devant le Mac. " + iterate
	}
	return fmt.Sprintf("Depuis l'inbox : « %s » lance une session qui approuve la version dont l'empreinte commence par celle entre parenthèses, celle de ce diff : refusée si le job a encore changé. %s",
		approveOptionPrefix, iterate)
}

func seriesCondition(p *config.Project, j *config.Job, item notify.NavetteItem, pb problem.Problem, truncated bool, prev state.NavetteItem, sameEvent bool) navetteCondition {
	last, first := pb.Latest(), pb.Runs[len(pb.Runs)-1]
	since, sig := first.ScheduledFor, pb.Kind+":"+first.ID
	if truncated && sameEvent && !prev.Since.IsZero() && !prev.Since.After(first.HappenedAt()) {
		since, sig = prev.Since, prev.Signature
	}
	at := func(t time.Time) string { return t.In(p.Location).Format(timeLayout) }
	key := strings.Replace(strings.TrimPrefix(item.Key, "ags:"), ":", "/", 1)
	unit := "run"
	if pb.Kind == problem.Missed {
		unit = "occurrence"
	}
	var actions []state.NavetteAction
	count := plural(pb.Count, unit)
	if truncated {
		count = fmt.Sprintf("%d+ %ss", pb.Count, unit)
	}
	switch pb.Kind {
	case problem.Missed:
		item.Title, item.Status = key+" missed occurrences", navetteUnread
		item.Description = fmt.Sprintf("%s missed since %s, the last at %s: the Mac was asleep or off, or the daemon stopped.",
			count, at(since), at(pb.Last))
	case problem.Failed:
		item.Title, item.Status = key+" en échec", navetteWaiting
		item.Target, item.Options, actions = repairActions(p, j, last, state.ActionDiagnose)
		item.Description = failedDescription(key, last, at(since), pb.Count, truncated, repairHelp(item.Target, "ce qui bloque"))
	default:
		item.Title, item.Status = key+": precheck fails", navetteWaiting
		item.Target, item.Options, actions = repairActions(p, j, last, state.ActionDiagnose)
		item.Description = precheckDescription(key, j, last, at(since), pb.Count, truncated, repairHelp(item.Target, "le precheck"))
	}
	return navetteCondition{event: pb.Kind, item: item, sig: sig, since: since, actions: actions, notice: pb.Kind == problem.Missed}
}

const (
	rerunOption    = "Relancer"
	diagnoseOption = "Diagnostiquer"
	precheckShown  = 120

	configErrorShown = 500
)

func repairActions(p *config.Project, j *config.Job, last *state.Run, freeText string) (string, []string, []state.NavetteAction) {
	action := func(label, kind string) state.NavetteAction {
		return state.NavetteAction{Label: label, Kind: kind, Job: j.Key(), Fingerprint: j.Fingerprint, Run: last.ID}
	}
	return dispatchActions(p, []state.NavetteAction{
		action(rerunOption, state.ActionRerun), action(diagnoseOption, state.ActionDiagnose), action("", freeText),
	})
}

func precheckDescription(key string, j *config.Job, last *state.Run, since string, count int, truncated bool, help string) string {
	var b strings.Builder
	switch {
	case truncated:
		fmt.Fprintf(&b, "Le precheck échoue à chaque run depuis %s (plus de %d runs de suite) : le job ne tourne pas.", since, count)
	case count == 1:
		fmt.Fprintf(&b, "Le precheck a échoué le %s : le job n'a pas tourné.", since)
	default:
		fmt.Fprintf(&b, "Le precheck a échoué %d fois de suite depuis %s : le job ne tourne pas.", count, since)
	}
	precheck := strings.TrimSpace(j.Precheck)
	command := strings.TrimSpace(firstLine(precheck))
	if runes := []rune(command); len(runes) > precheckShown || command != precheck {
		command = string(runes[:min(len(runes), precheckShown)]) + "…"
	}
	fmt.Fprintf(&b, "\n\n**Ce qui a planté** : le precheck %s (%s).", inlineCode(command), precheckExit(last))
	if line := lastLine(last.PrecheckTail); line != "" {
		fmt.Fprintf(&b, " Dernière ligne de sa sortie : %s", inlineCode(line))
	} else {
		fmt.Fprintf(&b, " Rien de conservé de sa sortie : elle est dans `ags show %s`.", last.ID)
	}
	fmt.Fprintf(&b, "\n\n**À faire** : corrige le precheck ou ce qu'il interroge (accès, réseau, service), puis relance avec `ags run %s` pour vérifier.%s", key, help)
	if last.PrecheckTail != "" {
		fence := codeFence(last.PrecheckTail)
		fmt.Fprintf(&b, "\n\nFin de la sortie du precheck :\n\n%s\n%s\n%s", fence, last.PrecheckTail, fence)
	}
	fmt.Fprintf(&b, "\n\nDétails : `ags show %s`. Cet item se ferme tout seul au prochain precheck qui passe.", last.ID)
	return b.String()
}

func repairHelp(target, what string) string {
	if target == "" {
		return ""
	}
	return fmt.Sprintf(" Depuis l'inbox : « %s » relance le job et met cet item à jour ; « %s », avec un texte libre si tu veux, lance une session qui cherche la cause et corrige %s, un changement du job repassant par son approbation.",
		rerunOption, diagnoseOption, what)
}

func precheckExit(r *state.Run) string {
	switch {
	case strings.HasPrefix(r.Reason, "precheck timeout after "):
		return "timeout après " + strings.TrimPrefix(r.Reason, "precheck timeout after ")
	case strings.HasPrefix(r.Reason, "start: "):
		return "n'a pas pu démarrer : " + inlineCode(strings.TrimPrefix(r.Reason, "start: "))
	case r.ExitCode != nil && *r.ExitCode == 0:
		return "exit 0, refusé par ags : " + r.Reason
	case r.ExitCode == nil:
		return shortReason(r)
	}
	return describeExit(r)
}

func failedDescription(key string, last *state.Run, since string, count int, truncated bool, help string) string {
	var b strings.Builder
	switch {
	case truncated:
		fmt.Fprintf(&b, "Le job échoue à chaque run depuis %s (plus de %d runs de suite).", since, count)
	case count == 1:
		fmt.Fprintf(&b, "Le job a échoué le %s et aucun run n'est passé depuis.", since)
	default:
		fmt.Fprintf(&b, "Le job a échoué %d fois de suite depuis %s.", count, since)
	}
	what, todo := failureCause(key, last)
	fmt.Fprintf(&b, "\n\n**Ce qui a planté** : %s.", what)
	if line := lastLine(last.StderrTail); line != "" {
		fmt.Fprintf(&b, " Erreur : %s", inlineCode(line))
	} else {
		fmt.Fprintf(&b, " Rien sur stderr : la sortie est dans `ags show %s`.", last.ID)
	}
	fmt.Fprintf(&b, "\n\n**À faire** : %s%s", todo, help)
	switch {
	case last.StagedState == state.StagedDiscarded && last.PrecheckFound:
		b.WriteString("\n\nLe precheck avait trouvé du travail : son état n'a pas été validé, le prochain run le retrouvera.")
	case last.StagedState == state.StagedDiscarded:
		b.WriteString("\n\nL'état préparé par le precheck n'a pas été validé : le prochain run repart du même point.")
	case last.PrecheckFound:
		b.WriteString("\n\nLe precheck avait trouvé du travail, peut-être perdu : s'il a avancé son curseur dans `AGS_JOB_STATE_DIR`, le prochain run ne le reverra pas (`AGS_STAGED_STATE_DIR` évite cette perte).")
	}
	if last.StderrTail != "" {
		fence := codeFence(last.StderrTail)
		fmt.Fprintf(&b, "\n\nFin du stderr :\n\n%s\n%s\n%s", fence, last.StderrTail, fence)
	}
	fmt.Fprintf(&b, "\n\nDétails : `ags show %s`. Cet item se ferme tout seul dès qu'un run réussit ou qu'un precheck passe sans rien à faire.", last.ID)
	return b.String()
}

func failureCause(key string, r *state.Run) (what, todo string) {
	took, exit, command := formatTook(problem.Duration(r)), describeExit(r), inlineCode(r.Command)
	rerun := "relance avec `ags run " + key + "` pour vérifier."
	switch problem.Cause(r) {
	case problem.CauseNotStarted:
		return "la commande " + command + " n'a pas pu démarrer (" + inlineCode(strings.TrimPrefix(r.Reason, "start: ")) + ")",
			"corrige la commande " + command + " dans la config machine (`ags doctor` vérifie que son programme est trouvé), puis " + rerun
	case problem.CauseInterrupted:
		return "le daemon s'est arrêté pendant le run (redémarrage, mise à jour d'ags, Mac éteint)",
			"rien si ces arrêts étaient voulus, le prochain run repartira normalement. Sinon, regarde pourquoi le daemon s'arrête dans `daemon.log`."
	case problem.CauseTimeout:
		return "l'agent a dépassé le timeout de la commande " + command + " (" + r.Reason + ")",
			"regarde où il s'est arrêté, puis allonge le `timeout` de la commande ou découpe le job."
	case problem.CauseCommand:
		return fmt.Sprintf("la commande %s a échoué (%s après %s)", command, exit, took),
			"corrige la cause de l'erreur, puis " + rerun
	case problem.CauseNoAgent:
		return fmt.Sprintf("la commande %s s'est arrêtée au bout de %s (%s) sans lancer l'agent", command, took, exit),
			"l'agent n'a jamais démarré, relancer ne suffira pas : corrige la commande " + command + " ou le script qu'elle appelle, puis " + rerun
	}
	return fmt.Sprintf("l'agent a échoué (%s après %s)", exit, took),
		"lis sa sortie, corrige ce qui l'a bloqué, puis " + rerun
}

func lastLine(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

func describeExit(r *state.Run) string {
	switch {
	case r.ExitCode == nil:
		return shortReason(r)
	case *r.ExitCode < 0:
		return "tué par un signal"
	}
	return fmt.Sprintf("exit %d", *r.ExitCode)
}

func formatTook(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d s", int(d.Round(time.Second)/time.Second))
	}
	return config.FormatDuration(d)
}

const longestFence = 80

var unquotable = regexp.MustCompile("`{" + strconv.Itoa(longestFence) + ",}")

var plainRef = regexp.MustCompile(`^(` +
	`([A-Za-z]+ )?(` +
	`https?://[A-Za-z0-9]+(-+[A-Za-z0-9]+)*(\.[A-Za-z0-9]+(-+[A-Za-z0-9]+)*)+(:[0-9]+)?(/|[/?#][\p{L}\p{N}._~,@/?#&=%+:-]*[\p{L}\p{N}/])?` +
	`|([A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9]+(([._]|-+)[A-Za-z0-9]+)*)?#[0-9]+` +
	`|[0-9A-Fa-f]{7,40}(\.{2,3}[0-9A-Fa-f]{7,40})?` +
	`)` +
	`)$`)

func linkable(ref string) string {
	if plainRef.MatchString(ref) {
		return ref
	}
	return inlineCode(ref)
}

func shorten(text string, limit int) string {
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return text
}

func inlineCode(text string) string {
	text = unquotable.ReplaceAllString(diff.VisibleLine(text), strings.Repeat("`", longestFence-1))
	fence := strings.Repeat("`", longestBackticks(text)+1)
	if strings.Contains(text, "`") {
		return fence + " " + text + " " + fence
	}
	return fence + text + fence
}

func codeFence(text string) string {
	return strings.Repeat("`", max(3, longestBackticks(text)+1))
}

func longestBackticks(text string) int {
	longest, run := 0, 0
	for _, c := range text {
		if c == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	return longest
}

func (d *Daemon) noReportCondition(p *config.Project, item notify.NavetteItem, job problem.Job, prev state.NavetteItem) (navetteCondition, bool) {
	runs := job.Unreported()
	tracked, open := strings.CutPrefix(prev.Signature, eventNoReport+":")
	if open {
		if r, err := d.store.FindRun(tracked); err == nil && r.StartedAt != nil {
			within := d.machine.ReportWithin(r.Command)
			if r.Unreported(within, r.StartedAt.Add(within+time.Second)) {
				runs = append([]*state.Run{r}, runs...)
			}
		}
	}
	if len(runs) == 0 {
		return navetteCondition{}, false
	}
	r := runs[0]
	key := strings.Replace(strings.TrimPrefix(item.Key, "ags:"), ":", "/", 1)
	item.Title, item.Status = key+": no report", navetteWaiting
	item.Description = fmt.Sprintf("Run handed off at %s, no `ags report` within %s: look at the agent it was handed to.\n\nDetails: `ags show %s`.",
		r.StartedAt.In(p.Location).Format(timeLayout), config.FormatDuration(d.machine.ReportWithin(r.Command)), r.ID)
	return navetteCondition{event: eventNoReport, item: item, sig: eventNoReport + ":" + r.ID}, true
}

func (d *Daemon) resolution(st *state.State, key string, prev state.NavetteItem, now time.Time) string {
	event, _, _ := strings.Cut(prev.Signature, ":")
	switch {
	case event == eventInvalid:
		return "Config fixed."
	case key == navetteHealthKey:
		return "Plus rien à signaler sur le daemon."
	}
	j := d.configuredJob(strings.TrimSuffix(key, approvalSuffix))
	switch {
	case j == nil:
		return "No longer configured in ags."
	case !j.Enabled:
		return "Job paused."
	case d.machine.Commands[j.CommandName] == nil:
		return "Its command is no longer defined in the machine config."
	}
	switch event {
	case eventUnapproved:
		if !strings.HasSuffix(key, approvalSuffix) && !st.Approved(j) {
			return "La demande d'approbation a maintenant son propre item."
		}
		return "Approved."
	case problem.Blocked, problem.AgentFailed:
		return "Plus rien n'attend sur le rapport de l'agent : il a été remplacé, un run plus récent a rapporté, ou il date de plus de 7 jours."
	case eventNoReport:
		return "No longer awaiting a report."
	case state.StatusPrecheckError:
		return "Le precheck passe de nouveau."
	case state.StatusFailed:
		return d.failureResolution(key, j)
	case state.StatusMissed:
		return "Ran again."
	}
	if event == problem.CircuitOpen {
		return "Coupe-circuit refermé : le job transmet de nouveau."
	}
	if healthKinds[event] {
		return d.healthResolution(j, event, now)
	}
	return "Resolved."
}

func (d *Daemon) failureResolution(key string, j *config.Job) string {
	project := strings.TrimSuffix(strings.TrimPrefix(key, "ags:"), ":"+j.Name)
	var loc *time.Location
	if lp := d.projects[project]; lp != nil && lp.project != nil {
		loc = lp.project.Location
	}
	for _, r := range problem.Of(d.store, d.machine, d.store.RecentRuns(project, j.Name, navetteLookBack), time.Now()).Runs() {
		at := r.HappenedAt()
		if loc != nil {
			at = at.In(loc)
		}
		switch {
		case r.Status == state.StatusSucceeded:
			return "Le job est revenu à la normale : le run du " + at.Format(timeLayout) + " a réussi."
		case problem.NothingToDo(r):
			return "Le job est revenu à la normale : le precheck du " + at.Format(timeLayout) + " est passé sans rien à faire."
		case r.Status == state.StatusFailed:
			return "Un seul échec, sans suite : ags ne remonte un job qu'après plusieurs échecs de suite."
		}
	}
	return "Le job n'est plus en échec."
}

func (d *Daemon) configuredJob(key string) *config.Job {
	for name, lp := range d.projects {
		if lp.project == nil {
			continue
		}
		for _, j := range lp.project.Jobs {
			if key == navettePrefix(name)+j.Name {
				return j
			}
		}
	}
	return nil
}

func shortReason(r *state.Run) string {
	reason, _, _ := strings.Cut(r.Reason, ": ")
	if reason == "" {
		return r.Status
	}
	return reason
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
