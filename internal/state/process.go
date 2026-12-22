package state

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
	"time"
)

const legacyOwnerSlack = time.Minute

type processStart struct {
	identity string
	at       time.Time
}

func ProcessIdentity(pid int) string {
	return startOf(pid).identity
}

func ProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, fs.ErrPermission)
}

func (r *Run) OwnerAlive() bool {
	if !ProcessAlive(r.OwnerPID) {
		return false
	}
	current := startOf(r.OwnerPID)
	switch {
	case current.identity == "":
		return true
	case r.OwnerIdentity != "":
		return r.OwnerIdentity == current.identity
	case r.StartedAt == nil:
		return true
	}
	return !current.at.After(r.StartedAt.Add(legacyOwnerSlack))
}
