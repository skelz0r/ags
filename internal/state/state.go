package state

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"syscall"
	"time"

	"github.com/skelz0r/ags/internal/config"
	"github.com/skelz0r/ags/internal/paths"
)

type Approval struct {
	Fingerprint string    `json:"fingerprint"`
	Text        string    `json:"text"`
	ApprovedAt  time.Time `json:"approved_at"`
	Origin      string    `json:"origin,omitempty"`
}

type Daemon struct {
	PID        int               `json:"pid"`
	StartedAt  time.Time         `json:"started_at"`
	LastTick   time.Time         `json:"last_tick"`
	Executable string            `json:"executable,omitempty"`
	Revision   string            `json:"revision,omitempty"`
	BuiltAt    time.Time         `json:"built_at,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
}

type ConfigError struct {
	Message string    `json:"message"`
	Since   time.Time `json:"since"`
}

type NavetteItem struct {
	Title       string          `json:"title"`
	Dir         string          `json:"dir,omitempty"`
	Signature   string          `json:"signature"`
	Status      string          `json:"status,omitempty"`
	Since       time.Time       `json:"since,omitempty"`
	Description string          `json:"description"`
	PostedAt    time.Time       `json:"posted_at"`
	Actions     []NavetteAction `json:"actions,omitempty"`
}

type NavetteRefusal struct {
	Signature string    `json:"signature,omitempty"`
	Status    string    `json:"status"`
	Reason    string    `json:"reason"`
	Since     time.Time `json:"since"`
	TriedAt   time.Time `json:"tried_at"`
}

const (
	ActionApprove  = "approve"
	ActionIterate  = "iterate"
	ActionRerun    = "rerun"
	ActionDiagnose = "diagnose"
	ActionAnswer   = "answer"
	ActionResume   = "resume"
	ActionRaise    = "raise"
	ActionMute     = "mute"
	ActionSnooze   = "snooze"
	ActionFix      = "fix"
)

type DispatchedPane struct {
	Item        string    `json:"item"`
	Mux         string    `json:"mux"`
	ID          string    `json:"id"`
	Identity    string    `json:"identity"`
	Program     string    `json:"program"`
	Socket      string    `json:"socket,omitempty"`
	Fingerprint string    `json:"fingerprint,omitempty"`
	Run         string    `json:"run,omitempty"`
	At          time.Time `json:"at"`
	ResolvedAt  time.Time `json:"resolved_at,omitempty"`
}

func (p DispatchedPane) Same(other DispatchedPane) bool {
	return p.Mux == other.Mux && p.ID == other.ID && p.Identity == other.Identity && p.Item == other.Item && p.At.Equal(other.At)
}

func (p DispatchedPane) Resolved(st *State) bool {
	if !p.ResolvedAt.IsZero() {
		return true
	}
	item, open := st.Navette[p.Item]
	if !open {
		return true
	}
	for _, a := range item.Actions {
		if a.Fingerprint == p.Fingerprint && a.Run == p.Run {
			return false
		}
	}
	return true
}

type NavetteAction struct {
	Label       string `json:"label,omitempty"`
	Kind        string `json:"kind"`
	Job         string `json:"job"`
	Fingerprint string `json:"fingerprint"`
	Run         string `json:"run,omitempty"`
	Signal      string `json:"signal,omitempty"`
	Precheck    string `json:"precheck,omitempty"`
}

func (n NavetteItem) Action(label string) (NavetteAction, bool) {
	for _, a := range n.Actions {
		if a.Label == label {
			return a, true
		}
	}
	return NavetteAction{}, false
}

func (n NavetteItem) Offers(kind string) bool {
	return slices.ContainsFunc(n.Actions, func(a NavetteAction) bool { return a.Kind == kind })
}

type Outage struct {
	Since    time.Time `json:"since"`
	Precheck string    `json:"precheck"`
}

type State struct {
	Cursors         map[string]time.Time      `json:"cursors"`
	CursorSchedules map[string]string         `json:"cursor_schedules"`
	AbsentSince     map[string]time.Time      `json:"absent_since,omitempty"`
	LastSuccess     map[string]time.Time      `json:"last_success"`
	Approvals       map[string]Approval       `json:"approvals"`
	SharedJobs      map[string]bool           `json:"shared_jobs,omitempty"`
	RefusedLocal    map[string][]string       `json:"refused_local,omitempty"`
	Notified        map[string]string         `json:"notified"`
	ConfigErrors    map[string]ConfigError    `json:"config_errors"`
	Navette         map[string]NavetteItem    `json:"navette,omitempty"`
	NavetteRefused  map[string]NavetteRefusal `json:"navette_refused,omitempty"`
	Unavailable     map[string]Outage         `json:"unavailable,omitempty"`
	Handoffs        map[string]*Handoffs      `json:"handoffs,omitempty"`
	Circuits        map[string]*Circuit       `json:"circuits,omitempty"`
	Holds           map[string]SignalHold     `json:"holds,omitempty"`
	Panes           []DispatchedPane          `json:"panes,omitempty"`
	Daemon          Daemon                    `json:"daemon"`
	LastPrune       time.Time                 `json:"last_prune"`
}

func (s *State) init() {
	if s.Cursors == nil {
		s.Cursors = map[string]time.Time{}
	}
	if s.CursorSchedules == nil {
		s.CursorSchedules = map[string]string{}
	}
	if s.AbsentSince == nil {
		s.AbsentSince = map[string]time.Time{}
	}
	if s.LastSuccess == nil {
		s.LastSuccess = map[string]time.Time{}
	}
	if s.Approvals == nil {
		s.Approvals = map[string]Approval{}
	}
	if s.SharedJobs == nil {
		s.SharedJobs = map[string]bool{}
	}
	if s.RefusedLocal == nil {
		s.RefusedLocal = map[string][]string{}
	}
	if s.Notified == nil {
		s.Notified = map[string]string{}
	}
	if s.ConfigErrors == nil {
		s.ConfigErrors = map[string]ConfigError{}
	}
	if s.Navette == nil {
		s.Navette = map[string]NavetteItem{}
	}
	if s.NavetteRefused == nil {
		s.NavetteRefused = map[string]NavetteRefusal{}
	}
	if s.Unavailable == nil {
		s.Unavailable = map[string]Outage{}
	}
	if s.Handoffs == nil {
		s.Handoffs = map[string]*Handoffs{}
	}
	if s.Circuits == nil {
		s.Circuits = map[string]*Circuit{}
	}
}

func (s *State) ForgetCursor(key string) {
	delete(s.Cursors, key)
	delete(s.CursorSchedules, key)
	delete(s.AbsentSince, key)
	delete(s.Unavailable, key)
}

type Store struct {
	Paths paths.Paths
	Cache *RunCache
}

func Open(p paths.Paths) (*Store, error) {
	if err := os.MkdirAll(p.StateDir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(p.StateDir, 0o700); err != nil {
		return nil, err
	}
	return &Store{Paths: p}, nil
}

func (s *Store) Read() (*State, error) {
	st, _, err := s.read()
	return st, err
}

func (s *Store) read() (*State, []byte, error) {
	st := &State{}
	data, err := os.ReadFile(s.Paths.StateFile())
	if errors.Is(err, fs.ErrNotExist) {
		st.init()
		return st, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if err := json.Unmarshal(data, st); err != nil {
		return nil, nil, fmt.Errorf("%s is unreadable: %w", s.Paths.StateFile(), err)
	}
	st.init()
	return st, data, nil
}

func (s *Store) Update(fn func(*State) error) error {
	lock, err := os.OpenFile(s.Paths.StateLock(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	st, stored, err := s.read()
	if err != nil {
		return err
	}
	if err := fn(st); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if bytes.Equal(data, stored) {
		return nil
	}
	if err := config.WriteFileAtomic(s.Paths.StateFile(), data, 0o600); err != nil {
		return fmt.Errorf("%s cannot be saved: %w", s.Paths.StateFile(), err)
	}
	return nil
}
