package state

import "time"

const (
	HoldMuted   = "muted"
	HoldSnoozed = "snoozed"
	HoldFixed   = "fixed"
)

type SignalHold struct {
	Kind   string    `json:"kind"`
	At     time.Time `json:"at"`
	Until  time.Time `json:"until,omitempty"`
	Reason string    `json:"reason,omitempty"`
}

func SignalKey(job, signal string) string { return job + ":" + signal }

func (h SignalHold) Holds(now, last time.Time) bool {
	switch h.Kind {
	case HoldMuted:
		return true
	case HoldSnoozed:
		return now.Before(h.Until)
	case HoldFixed:
		return !last.After(h.At)
	}
	return false
}

func (s *State) Held(job, signal string, now, last time.Time) (SignalHold, bool) {
	h, found := s.Holds[SignalKey(job, signal)]
	return h, found && h.Holds(now, last)
}

func (s *State) Hold(job, signal string, h SignalHold) {
	if s.Holds == nil {
		s.Holds = map[string]SignalHold{}
	}
	s.Holds[SignalKey(job, signal)] = h
}
