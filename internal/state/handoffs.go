package state

import (
	"sort"
	"time"
)

const (
	HandoffDaysKept = 15
	HandoffRecent   = 24 * time.Hour
	handoffDay      = "2006-01-02"
)

type Handoffs struct {
	Days   map[string]int `json:"days"`
	Recent []time.Time    `json:"recent,omitempty"`
}

func (h *Handoffs) add(at time.Time) {
	if h.Days == nil {
		h.Days = map[string]int{}
	}
	h.Days[at.Local().Format(handoffDay)]++
	h.Recent = append(h.Recent, at)
	h.trim(at)
}

func (h *Handoffs) trim(now time.Time) {
	oldest := now.Local().AddDate(0, 0, -HandoffDaysKept).Format(handoffDay)
	for day := range h.Days {
		if day < oldest {
			delete(h.Days, day)
		}
	}
	kept := h.Recent[:0]
	for _, t := range h.Recent {
		if now.Sub(t) < HandoffRecent {
			kept = append(kept, t)
		}
	}
	h.Recent = kept
}

func (h *Handoffs) Within(now time.Time, since time.Time) int {
	if h == nil {
		return 0
	}
	count := 0
	for _, t := range h.Recent {
		if now.Sub(t) < HandoffRecent && !t.Before(since) && !t.After(now) {
			count++
		}
	}
	return count
}

func (h *Handoffs) DailyBefore(now time.Time, days int) []int {
	if h == nil {
		return nil
	}
	today := now.Local().Format(handoffDay)
	oldest := now.Local().AddDate(0, 0, -days).Format(handoffDay)
	var counts []int
	for day, n := range h.Days {
		if day < today && day >= oldest && n > 0 {
			counts = append(counts, n)
		}
	}
	sort.Ints(counts)
	return counts
}

func (s *Store) CountHandoff(r *Run, at time.Time) error {
	return s.Update(func(st *State) error {
		h := st.Handoffs[r.Key()]
		if h == nil {
			h = &Handoffs{}
			st.Handoffs[r.Key()] = h
		}
		h.add(at)
		return nil
	})
}

type Circuit struct {
	Open      bool      `json:"open"`
	OpenedAt  time.Time `json:"opened_at,omitempty"`
	Ceiling   int       `json:"ceiling,omitempty"`
	Count     int       `json:"count,omitempty"`
	Raised    int       `json:"raised,omitempty"`
	ResumedAt time.Time `json:"resumed_at,omitempty"`
}
