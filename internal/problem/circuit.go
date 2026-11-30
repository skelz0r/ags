package problem

import (
	"fmt"
	"time"

	"github.com/skelz0r/ags/internal/config"
	"github.com/skelz0r/ags/internal/state"
)

const CircuitOpen = "circuit_open"

func Breakable(cfg *config.Job) bool { return cfg != nil && cfg.Precheck != "" }

func HandoffCeiling(cfg *config.Job, handoffs *state.Handoffs, circuit *state.Circuit, now time.Time) int {
	switch {
	case cfg != nil && cfg.MaxHandoffs > 0:
		return cfg.MaxHandoffs
	case circuit != nil && circuit.Raised > 0:
		return circuit.Raised
	}
	ceiling, _ := Ceiling(handoffs, now)
	return ceiling
}

func HandoffsCounted(handoffs *state.Handoffs, circuit *state.Circuit, now time.Time) int {
	var since time.Time
	if circuit != nil {
		since = circuit.ResumedAt
	}
	return handoffs.Within(now, since)
}

func (j Job) WithCircuit(c *state.Circuit) Job {
	j.circuit = c
	return j
}

func (j Job) circuitOpen() (Problem, bool) {
	c := j.circuit
	if c == nil || !c.Open || !Breakable(j.config) {
		return Problem{}, false
	}
	var held []*state.Run
	for _, r := range j.history {
		if r.Status == state.StatusSkipped && r.Reason == state.ReasonCircuit && !r.LastScheduled().Before(c.OpenedAt) {
			held = append(held, r)
		}
	}
	runs := held
	if len(runs) == 0 {
		runs = j.handedOff(c.OpenedAt.Add(-state.HandoffRecent))
	}
	if len(runs) == 0 && len(j.history) > 0 {
		runs = j.history[:1]
	}
	if len(runs) == 0 {
		return Problem{}, false
	}
	count := 0
	for _, r := range held {
		count += max(1, r.SkippedCount)
	}
	return Problem{Kind: CircuitOpen, Runs: runs, Count: count, Since: c.OpenedAt, Last: j.now,
		Detail: fmt.Sprintf("circuit open since %s after %d hand-offs in 24h (ceiling %d): the precheck still runs, nothing is handed off", c.OpenedAt.Local().Format("Mon 02 Jan 15:04"), c.Count, c.Ceiling)}, true
}
