package cli

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/skelz0r/ags/internal/config"
	"github.com/skelz0r/ags/internal/diff"
	"github.com/skelz0r/ags/internal/paths"
	"github.com/skelz0r/ags/internal/problem"
	"github.com/skelz0r/ags/internal/state"
)

const (
	AttentionDaemon        = "daemon"
	AttentionConfig        = "config"
	AttentionPrecheckError = problem.PrecheckError
	AttentionFailed        = problem.Failed
	AttentionBlocked       = problem.Blocked
	AttentionAgentFailed   = problem.AgentFailed
	AttentionNoReport      = problem.NoReport
	AttentionMissed        = problem.Missed
	AttentionUnapproved    = "unapproved"
	AttentionMachine       = "machine"
	AttentionNavette       = "navette"

	recentWindow = 24 * time.Hour
)

var attentionOrder = []string{AttentionDaemon, AttentionConfig, problem.CircuitOpen, problem.Loop, AttentionPrecheckError, problem.PrecheckFlaky, AttentionFailed, AttentionBlocked, AttentionAgentFailed, AttentionNoReport, AttentionNavette, AttentionMachine, AttentionMissed, AttentionUnapproved,
	problem.SilentSkip, problem.SkipWarnings, problem.Unproductive, problem.SlowPrecheck}

type AttentionItem struct {
	Kind        string     `json:"kind"`
	Key         string     `json:"key,omitempty"`
	Project     string     `json:"project,omitempty"`
	Job         string     `json:"job,omitempty"`
	Count       int        `json:"count,omitempty"`
	Since       *time.Time `json:"since,omitempty"`
	Last        *time.Time `json:"last,omitempty"`
	Summary     string     `json:"summary"`
	Run         string     `json:"run,omitempty"`
	Ref         string     `json:"ref,omitempty"`
	File        string     `json:"file,omitempty"`
	Line        int        `json:"line,omitempty"`
	Fingerprint string     `json:"fingerprint,omitempty"`
	Advisory    bool       `json:"advisory,omitempty"`
}

type DaemonView struct {
	Alive    bool       `json:"alive"`
	Detail   string     `json:"detail"`
	LastTick *time.Time `json:"last_tick,omitempty"`
}

type Attention struct {
	Daemon DaemonView      `json:"daemon"`
	Items  []AttentionItem `json:"items"`
	Recent []FeedEntry     `json:"recent"`
}

func (a *App) attention(args []string) (result, error) {
	f := newFlags("attention")
	if err := f.parse(args, 0, 0); err != nil {
		return result{}, err
	}
	at, err := a.collectAttention()
	if err != nil {
		return result{}, err
	}
	return result{data: at, text: attentionText(at, a.Now()), verbatim: true}, nil
}

func (a *App) collectAttention() (Attention, error) {
	now := a.Now()
	store, err := a.store()
	if err != nil {
		return Attention{}, err
	}
	st, err := store.Read()
	if err != nil {
		return Attention{}, err
	}
	at := Attention{Items: []AttentionItem{}, Recent: []FeedEntry{}}
	alive, detail := DaemonAlive(st, now)
	at.Daemon = DaemonView{Alive: alive, Detail: detail}
	if !st.Daemon.LastTick.IsZero() {
		tick := st.Daemon.LastTick
		at.Daemon.LastTick = &tick
	}
	if !alive {
		at.Items = append(at.Items, AttentionItem{Kind: AttentionDaemon, Summary: "daemon down: " + detail})
	}
	for _, f := range problem.MachineFindings(st.Daemon) {
		at.Items = append(at.Items, AttentionItem{Kind: AttentionMachine, Summary: f.Detail})
	}

	m, machineIssues := a.loadMachine()
	if m.HasChannel(config.ChannelNavette) {
		at.Items = append(at.Items, refusedItems(st)...)
	}
	home := a.Getenv("HOME")
	for _, issue := range machineIssues {
		at.Items = append(at.Items, configItem("", issue, home))
	}
	known := map[string]*config.Job{}
	invalid := map[string]bool{}
	reg, err := a.registry()
	if err != nil {
		return Attention{}, err
	}
	for _, entry := range reg.Projects {
		p, issues := a.load(config.Loader{Machine: m, SkipIgnoreCheck: true}, entry.Name, entry.Path)
		if len(issues) > 0 {
			invalid[entry.Name] = true
			for _, issue := range issues {
				at.Items = append(at.Items, configItem(entry.Name, issue, home))
			}
			continue
		}
		for _, j := range p.Jobs {
			known[j.Key()] = j
			if st.Approved(j) || !j.Enabled {
				continue
			}
			summary := "changed since its approval: review the diff"
			review := st.Review(j)
			if review.First {
				summary = "never approved"
			}
			if review.Note != "" {
				summary = review.Note
			}
			at.Items = append(at.Items, AttentionItem{Kind: AttentionUnapproved, Key: j.Key(), Project: j.Project, Job: j.Name, Summary: summary, Fingerprint: review.Fingerprint, File: paths.Abbreviate(j.File, home), Line: j.Line})
		}
	}

	runs, err := store.ListRuns(state.Filter{})
	if err != nil {
		return Attention{}, err
	}
	var kept []*state.Run
	for _, r := range runs {
		if known[r.Key()] != nil || invalid[r.Project] {
			kept = append(kept, r)
		}
	}
	at.Items = append(at.Items, runItems(store, m, kept, now, known, st)...)
	at.Recent = recentReports(kept, now)

	rank := map[string]int{}
	for i, k := range attentionOrder {
		rank[k] = i
	}
	sort.SliceStable(at.Items, func(i, j int) bool {
		x, y := at.Items[i], at.Items[j]
		if rank[x.Kind] != rank[y.Kind] {
			return rank[x.Kind] < rank[y.Kind]
		}
		if x.Last != nil && y.Last != nil && !x.Last.Equal(*y.Last) {
			return x.Last.After(*y.Last)
		}
		return x.Key < y.Key
	})
	return at, nil
}

func refusedItems(st *state.State) []AttentionItem {
	var items []AttentionItem
	for _, key := range slices.Sorted(maps.Keys(st.NavetteRefused)) {
		refused := st.NavetteRefused[key]
		items = append(items, AttentionItem{Kind: AttentionNavette, Since: &refused.Since, Last: &refused.TriedAt,
			Summary: fmt.Sprintf("navette refuses the inbox item %s (%s): %s", key, refused.Status, oneLine(refused.Reason))})
	}
	return items
}

func configItem(project string, issue config.Issue, home string) AttentionItem {
	return AttentionItem{Kind: AttentionConfig, Project: project, Summary: issue.Message, File: paths.Abbreviate(issue.File, home), Line: issue.Line}
}

func runItems(store *state.Store, m *config.Machine, runs []*state.Run, now time.Time, jobs map[string]*config.Job, st *state.State) []AttentionItem {
	byJob := map[string][]*state.Run{}
	var keys []string
	for _, r := range runs {
		if byJob[r.Key()] == nil {
			keys = append(keys, r.Key())
		}
		byJob[r.Key()] = append(byJob[r.Key()], r)
	}
	var items []AttentionItem
	for _, key := range keys {
		for _, p := range problem.Of(store, m, byJob[key], now).With(jobs[key], st.Handoffs[key]).WithCircuit(st.Circuits[key]).Listed(key, st) {
			items = append(items, problemItem(p, m))
		}
	}
	return items
}

func problemItem(p problem.Problem, m *config.Machine) AttentionItem {
	r := p.Latest()
	since, last := p.Since, p.Last
	item := AttentionItem{Kind: p.Kind, Key: r.Key(), Project: r.Project, Job: r.Job, Run: r.ID, Count: p.Count, Since: &since, Last: &last, Summary: oneLine(r.Reason), Ref: p.Ref, Advisory: p.Advisory()}
	if p.Detail != "" {
		item.Summary = p.Detail
	}
	switch p.Kind {
	case problem.Failed:
		if item.Summary == "" && r.ExitCode != nil {
			item.Summary = fmt.Sprintf("exit %d", *r.ExitCode)
		}
	case problem.Blocked, problem.AgentFailed:
		item.Summary, item.Ref = oneLine(r.Report.Summary), r.Report.Ref
	case problem.NoReport:
		item.Summary = fmt.Sprintf("handed off, no ags report within %s", config.FormatDuration(m.ReportWithin(r.Command)))
	}
	return item
}

func recentReports(runs []*state.Run, now time.Time) []FeedEntry {
	from := now.Add(-recentWindow)
	recent := []FeedEntry{}
	for _, r := range runs {
		if r.Report == nil || r.Report.Status != state.ReportDone || r.Report.At.Before(from) {
			continue
		}
		recent = append(recent, FeedEntry{At: r.Report.At, Run: r.ID, Project: r.Project, Job: r.Job, Source: FeedAgent, Status: r.Report.Status, Summary: oneLine(r.Report.Summary), Ref: r.Report.Ref})
	}
	sort.SliceStable(recent, func(i, j int) bool { return recent[i].At.After(recent[j].At) })
	return recent
}

func AttentionLabel(kind string) string {
	switch kind {
	case AttentionPrecheckError:
		return "ERROR"
	case AttentionAgentFailed:
		return "agent failed"
	case AttentionNoReport:
		return "no report"
	case AttentionBlocked, AttentionUnapproved, AttentionMachine:
		return kind
	case problem.PrecheckFlaky:
		return "FLAKY"
	case problem.CircuitOpen:
		return "CIRCUIT"
	case problem.SilentSkip:
		return "silent skip"
	case problem.SkipWarnings:
		return "warnings"
	case problem.Unproductive:
		return "unproductive"
	case problem.SlowPrecheck:
		return "slow precheck"
	}
	return strings.ToUpper(kind)
}

func (i AttentionItem) Where() string {
	switch {
	case i.Key != "":
		return i.Key
	case i.Project != "":
		return i.Project
	}
	return "ags"
}

func (i AttentionItem) Headline(now time.Time) string {
	var parts []string
	switch {
	case i.Kind == AttentionPrecheckError || i.Kind == AttentionFailed:
		parts = append(parts, "failing since "+ago(now, *i.Since))
	case i.Kind == AttentionNoReport || i.Kind == AttentionMissed || i.Kind == AttentionNavette:
		parts = append(parts, "since "+ago(now, *i.Since))
	case i.Last != nil:
		parts = append(parts, ago(now, *i.Last)+" ago")
	}
	if i.Count > 1 {
		parts = append(parts, fmt.Sprintf("x%d", i.Count))
	}
	return strings.Join(parts, ", ")
}

func (i AttentionItem) Detail() string {
	text := i.Summary
	if i.Kind == AttentionConfig && i.File != "" {
		where := i.File
		if i.Line > 0 {
			where = fmt.Sprintf("%s:%d", i.File, i.Line)
		}
		text = where + ": " + text
	}
	return text
}

func ago(now, t time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "<1m"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

func attentionText(at Attention, now time.Time) string {
	var b strings.Builder
	if at.Daemon.Alive {
		fmt.Fprintf(&b, "daemon ok: %s\n", at.Daemon.Detail)
	}
	if len(at.Items) == 0 {
		b.WriteString("\nnothing waits for you\n")
	} else {
		fmt.Fprintf(&b, "\nATTENTION (%d)\n", len(at.Items))
	}
	for _, i := range at.Items {
		fmt.Fprintf(&b, "  %-32s %-12s %-24s %s\n", i.Where(), AttentionLabel(i.Kind), i.Headline(now), oneLine(i.Detail()))
		switch {
		case i.Ref != "":
			fmt.Fprintf(&b, "  %-32s → %s\n", "", oneLine(i.Ref))
		case i.Kind == AttentionUnapproved:
			fmt.Fprintf(&b, "  %-32s → ags approve %s\n", "", i.Key)
		case i.Run != "":
			fmt.Fprintf(&b, "  %-32s → ags show %s\n", "", i.Run)
		}
	}
	text := diff.VisibleText(b.String())
	if len(at.Recent) > 0 {
		text += "\nDONE (24h)\n"
		for _, e := range at.Recent {
			text += FeedLine(e, 0, false)
		}
	}
	return text
}
