package state

import (
	"strings"
	"time"

	"github.com/skelz0r/ags/internal/config"
)

func (s *State) Approved(j *config.Job) bool {
	approval := s.Approvals[j.Key()]
	switch {
	case j.Shared():
		return approval.Origin != config.OriginLocal && approval.Fingerprint == j.Fingerprint
	case s.leftSharedFile(j):
		return false
	}
	return j.SharedPreprompt() == "" || approval.Fingerprint == j.SharedPrepromptFingerprint()
}

func (s *State) leftSharedFile(j *config.Job) bool {
	approval, seen := s.Approvals[j.Key()]
	return !j.Shared() && (s.SharedJobs[j.Key()] || seen && approval.Origin != config.OriginLocal)
}

func (s *State) Approve(j *config.Job, now time.Time) {
	approval := Approval{Fingerprint: j.Fingerprint, Text: j.ApprovalText, ApprovedAt: now}
	if !j.Shared() {
		approval.Fingerprint, approval.Text, approval.Origin = j.SharedPrepromptFingerprint(), j.SharedPreprompt(), config.OriginLocal
		delete(s.SharedJobs, j.Key())
	}
	s.Approvals[j.Key()] = approval
}

func (s *State) MarkShared(p *config.Project) {
	for _, j := range p.Jobs {
		if j.Shared() {
			s.SharedJobs[j.Key()] = true
		}
	}
}

func (s *State) ForgetApprovals(matches func(key string) bool) {
	for key := range s.Approvals {
		if matches(key) {
			delete(s.Approvals, key)
		}
	}
	for noted := range s.Notified {
		if key, unapproved := strings.CutPrefix(noted, "unapproved:"); unapproved && matches(key) {
			delete(s.Notified, noted)
		}
	}
	for key := range s.SharedJobs {
		if matches(key) {
			delete(s.SharedJobs, key)
		}
	}
}

type Review struct {
	Before  string
	After   string
	First   bool
	Note    string
	Private bool

	Fingerprint string
}

func (s *State) Review(j *config.Job) Review {
	approval, seen := s.Approvals[j.Key()]
	if approval.Origin == config.OriginLocal && (j.Shared() || s.leftSharedFile(j)) {
		approval, seen = Approval{}, false
	}
	r := Review{Before: approval.Text, After: j.ApprovalText, First: !seen, Fingerprint: j.Fingerprint}
	switch {
	case s.leftSharedFile(j):
		r.Note = "no longer in " + config.SharedFileName + ", what " + config.LocalFileName + " says of it would run alone"
		r.Private = true
	case !j.Shared():
		r.After, r.Fingerprint = j.SharedPreprompt(), j.SharedPrepromptFingerprint()
		r.Note = "local job, the project preprompt goes into its prompt"
	}
	return r
}
