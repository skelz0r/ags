package problem

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/skelz0r/ags/internal/config"
	"github.com/skelz0r/ags/internal/state"
)

const (
	Runaway       = "runaway"
	Loop          = "loop"
	PrecheckFlaky = "precheck_flaky"
	SilentSkip    = "silent_skip"
	SkipWarnings  = "skip_warnings"
	Unproductive  = "unproductive"
	SlowPrecheck  = "slow_precheck"

	RunawayFloor        = 20
	RunawayFactor       = 5
	RunawayBaselineDays = 14
	RunawayMinDays      = 3

	LoopRepeats = 5
	LoopWindow  = 7 * 24 * time.Hour

	FlakyErrors = 3
	FlakyWindow = 24 * time.Hour

	AdvisoryWindow = 7 * 24 * time.Hour

	UnproductiveWindow = 14 * 24 * time.Hour
	UnproductiveIdle   = 3
	UnproductiveShare  = 0.6

	SlowSamples = 5
	SlowShare   = 0.75

	warningPrefix = "warning:"
)

var (
	Advisory = map[string]bool{SilentSkip: true, SkipWarnings: true, Unproductive: true, SlowPrecheck: true}
	health   = map[string]bool{Runaway: true, Loop: true, PrecheckFlaky: true, SilentSkip: true, SkipWarnings: true, Unproductive: true, SlowPrecheck: true}
)

func (j Job) With(cfg *config.Job, handoffs *state.Handoffs) Job {
	j.config, j.handoffs = cfg, handoffs
	return j
}

func (j Job) Health() []Problem {
	var found []Problem
	for _, derive := range []func() (Problem, bool){j.runaway, j.loop, j.precheckFlaky, j.silentSkip, j.skipWarnings, j.unproductive, j.slowPrecheck} {
		if p, ok := derive(); ok {
			found = append(found, p)
		}
	}
	return found
}

func Ceiling(handoffs *state.Handoffs, now time.Time) (ceiling int, baseline float64) {
	days := handoffs.DailyBefore(now, RunawayBaselineDays)
	if len(days) < RunawayMinDays {
		return RunawayFloor, 0
	}
	baseline = median(days)
	return max(RunawayFloor, int(math.Ceil(RunawayFactor*baseline))), baseline
}

func median(sorted []int) float64 {
	n := len(sorted)
	if n%2 == 1 {
		return float64(sorted[n/2])
	}
	return float64(sorted[n/2-1]+sorted[n/2]) / 2
}

func (j Job) runaway() (Problem, bool) {
	if j.handoffs == nil || j.config == nil || j.config.Precheck == "" {
		return Problem{}, false
	}
	count := j.handoffs.Within(j.now, time.Time{})
	ceiling, baseline := Ceiling(j.handoffs, j.now)
	if count <= ceiling {
		return Problem{}, false
	}
	recent := j.handoffs.Recent
	detail := fmt.Sprintf("%d hand-offs in 24h, ceiling %d", count, ceiling)
	if baseline > 0 {
		detail += fmt.Sprintf(" (%d x its daily median of %g)", RunawayFactor, baseline)
	}
	p := Problem{Kind: Runaway, Count: count, Since: recent[0], Last: recent[len(recent)-1], Detail: detail}
	p.Runs = j.handedOff(j.now.Add(-state.HandoffRecent))
	if len(p.Runs) == 0 && len(j.history) > 0 {
		p.Runs = j.history[:1]
	}
	return p, len(p.Runs) > 0
}

func (j Job) handedOff(since time.Time) []*state.Run {
	var runs []*state.Run
	for _, r := range j.history {
		if HandedOff(r) && !startedAt(r).Before(since) {
			runs = append(runs, r)
		}
	}
	return runs
}

func HandedOff(r *state.Run) bool {
	if !r.CommandStarted() {
		return false
	}
	switch r.Status {
	case state.StatusSucceeded, state.StatusFailed, state.StatusRunning:
		return true
	}
	return false
}

func (j Job) loop() (Problem, bool) {
	byRef := map[string][]*state.Run{}
	var order []string
	for _, r := range j.handedOff(j.now.Add(-LoopWindow)) {
		if r.Report == nil || r.Report.Ref == "" {
			continue
		}
		if byRef[r.Report.Ref] == nil {
			order = append(order, r.Report.Ref)
		}
		byRef[r.Report.Ref] = append(byRef[r.Report.Ref], r)
	}
	for i := len(order) - 1; i >= 0; i-- {
		ref := order[i]
		runs := byRef[ref]
		if len(runs) < LoopRepeats {
			continue
		}
		return Problem{Kind: Loop, Runs: runs, Count: len(runs), Ref: ref,
			Since: startedAt(runs[len(runs)-1]), Last: startedAt(runs[0]),
			Detail: fmt.Sprintf("%d hand-offs on the same item in 7 days", len(runs))}, true
	}
	return Problem{}, false
}

func (j Job) precheckFlaky() (Problem, bool) {
	if last := j.lastPrecheck(); last == nil || last.Status == state.StatusPrecheckError {
		return Problem{}, false
	}
	var errors []*state.Run
	for _, r := range j.history {
		if r.Status == state.StatusPrecheckError && j.now.Sub(r.PrecheckRanAt()) < FlakyWindow {
			errors = append(errors, r)
		}
	}
	if len(errors) < FlakyErrors {
		return Problem{}, false
	}
	return Problem{Kind: PrecheckFlaky, Runs: errors, Count: len(errors),
		Since: errors[len(errors)-1].PrecheckRanAt(), Last: errors[0].PrecheckRanAt(),
		Detail: fmt.Sprintf("%d precheck errors in 24h, the last: %s", len(errors), firstLine(errors[0].Reason))}, true
}

func (j Job) lastPrecheck() *state.Run {
	for _, r := range j.history {
		if j.store == nil || j.store.PrecheckRan(r) {
			return r
		}
	}
	return nil
}

func (j Job) lastPrecheckSkip() *state.Run {
	for _, r := range j.history {
		if j.now.Sub(r.PrecheckRanAt()) > AdvisoryWindow {
			return nil
		}
		if NothingToDo(r) {
			return r
		}
	}
	return nil
}

func (j Job) silentSkip() (Problem, bool) {
	r := j.lastPrecheckSkip()
	if r == nil || r.Reason != state.ReasonPrecheck {
		return Problem{}, false
	}
	return Problem{Kind: SilentSkip, Runs: []*state.Run{r}, Count: max(1, r.SkippedCount),
		Since: r.ScheduledFor, Last: r.PrecheckRanAt(),
		Detail: "the precheck skips without saying why (exit 1, nothing on stdout): a crash looks the same"}, true
}

func Warnings(r *state.Run) []string {
	lines := append([]string(nil), r.Warnings...)
	reason := strings.TrimPrefix(r.Reason, state.ReasonPrecheck+": ")
	for _, line := range strings.Split(reason, "\n") {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(line)), warningPrefix) {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	return lines
}

func (j Job) skipWarnings() (Problem, bool) {
	r := j.lastPrecheckSkip()
	if r == nil {
		return Problem{}, false
	}
	warnings := Warnings(r)
	if len(warnings) == 0 {
		return Problem{}, false
	}
	return Problem{Kind: SkipWarnings, Runs: []*state.Run{r}, Count: len(warnings),
		Since: r.ScheduledFor, Last: r.PrecheckRanAt(),
		Detail: fmt.Sprintf("the precheck skips with %s, the first: %s", plural(len(warnings), "warning"), warnings[0])}, true
}

func (j Job) unproductive() (Problem, bool) {
	var reports, idle []*state.Run
	for _, r := range j.history {
		if r.Report == nil || j.now.Sub(r.Report.At) > UnproductiveWindow {
			continue
		}
		reports = append(reports, r)
		if r.Report.Status == state.ReportNothing || r.Report.Status == state.ReportBlocked {
			idle = append(idle, r)
		}
	}
	if len(idle) < UnproductiveIdle || float64(len(idle)) < UnproductiveShare*float64(len(reports)) {
		return Problem{}, false
	}
	return Problem{Kind: Unproductive, Runs: idle, Count: len(idle),
		Since: idle[len(idle)-1].Report.At, Last: idle[0].Report.At,
		Detail: fmt.Sprintf("%d of its last %d reports in 14 days say nothing or blocked: the precheck lets through what the agent then drops", len(idle), len(reports))}, true
}

func PrecheckDuration(r *state.Run) (time.Duration, bool) {
	if r.PrecheckSeconds > 0 {
		return time.Duration(r.PrecheckSeconds * float64(time.Second)), true
	}
	if r.StartedAt == nil {
		return 0, false
	}
	switch {
	case r.CommandAt != nil:
		return r.CommandAt.Sub(*r.StartedAt), true
	case r.EndedAt != nil && (r.Status == state.StatusPrecheckError || NothingToDo(r)):
		return r.EndedAt.Sub(*r.StartedAt), true
	}
	return 0, false
}

func (j Job) slowPrecheck() (Problem, bool) {
	if j.config == nil || j.config.Precheck == "" || j.machine == nil {
		return Problem{}, false
	}
	timeout := j.config.EffectivePrecheckTimeout(j.machine)
	if timeout <= 0 {
		return Problem{}, false
	}
	var runs []*state.Run
	var durations []time.Duration
	for _, r := range j.history {
		if j.now.Sub(r.PrecheckRanAt()) > AdvisoryWindow {
			break
		}
		if d, ok := PrecheckDuration(r); ok {
			runs, durations = append(runs, r), append(durations, d)
		}
	}
	if len(durations) < SlowSamples {
		return Problem{}, false
	}
	sorted := append([]time.Duration(nil), durations...)
	sort.Slice(sorted, func(a, b int) bool { return sorted[a] < sorted[b] })
	p95 := sorted[int(math.Ceil(0.95*float64(len(sorted))))-1]
	if p95 <= time.Duration(SlowShare*float64(timeout)) {
		return Problem{}, false
	}
	return Problem{Kind: SlowPrecheck, Runs: runs, Count: len(runs),
		Since: runs[len(runs)-1].PrecheckRanAt(), Last: runs[0].PrecheckRanAt(),
		Detail: fmt.Sprintf("its precheck takes up to %s (p95 of %d entries) for a %s timeout", p95.Round(time.Second), len(durations), config.FormatDuration(timeout))}, true
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return line
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
