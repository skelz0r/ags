package daemon

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/skelz0r/ags/internal/config"
	"github.com/skelz0r/ags/internal/notify"
)

const (
	navetteStateKey = "ags:machine:@state"
	haltItemTitle   = "ags : plus aucun job ne part"
	haltOpen        = "open"
	haltClosing     = "closing"
)

type halt struct {
	failing bool
	posted  string
	busy    bool
	refused bool
	retryAt time.Time
}

func (d *Daemon) reportHalt(cause error, now time.Time) {
	alerted := d.haltMark() == haltOpen
	if !alerted && !d.halt.failing {
		d.notify(note{eventInvalid, "ags: no job runs", firstLine(cause.Error())})
		d.mu.Lock()
		d.halt.posted = ""
		d.mu.Unlock()
	}
	d.halt.failing = true
	if !alerted {
		d.markHalt(haltOpen)
	}
	d.postHalt(now, navetteWaiting, fmt.Sprintf("**Aucun job ne part** : le daemon ne peut pas lire ou enregistrer son état.\n\n%s\n\n**À faire** : corrige la cause. Si `%s` est illisible, répare-le. Remettre une copie plus ancienne relance ce qui a tourné depuis ; le supprimer efface les curseurs et les approbations. Cet item se ferme tout seul dès que l'état est de nouveau enregistré.",
		inlineCode(firstLine(cause.Error())), d.opts.Paths.StateFile()))
}

func (d *Daemon) endHalt(now time.Time) {
	d.halt.failing = false
	d.mu.Lock()
	itemOpen := d.halt.posted == navetteWaiting
	d.mu.Unlock()
	mark := d.haltMark()
	if !itemOpen && mark == "" {
		return
	}
	if mark == haltOpen {
		d.markHalt(haltClosing)
	}
	if !d.postsHalts() {
		os.Remove(d.opts.Paths.HaltedFile())
		return
	}
	d.postHalt(now, navetteDone, "L'état est de nouveau enregistré : les jobs repartent.")
}

func (d *Daemon) haltMark() string {
	data, _ := os.ReadFile(d.opts.Paths.HaltedFile())
	return strings.TrimSpace(string(data))
}

func (d *Daemon) markHalt(mark string) {
	if err := os.WriteFile(d.opts.Paths.HaltedFile(), []byte(mark+"\n"), 0o600); err != nil {
		d.logf("cannot mark the outage: %v", err)
	}
}

func (d *Daemon) postsHalts() bool {
	return d.opts.Navette != nil && d.machine.Notifies(config.ChannelNavette, eventInvalid)
}

func (d *Daemon) postHalt(now time.Time, status, description string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.postsHalts() || d.halt.busy || d.halt.posted == status || now.Before(d.halt.retryAt) {
		return
	}
	d.halt.busy = true
	item := notify.NavetteItem{Key: navetteStateKey, Title: haltItemTitle, Status: status, Description: description}
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		err := d.opts.Navette.Post(d.ctx, item)
		d.mu.Lock()
		defer d.mu.Unlock()
		d.halt.busy = false
		if err != nil {
			d.halt.retryAt = now.Add(NavetteRetryAfter)
			if !d.halt.refused {
				d.logf("navette: %s not posted, retrying every %s: %v", item.Key, config.FormatDuration(NavetteRetryAfter), err)
			}
			d.halt.refused = true
			return
		}
		d.halt.refused = false
		d.halt.posted = status
		if status == navetteDone && d.haltMark() == haltClosing {
			os.Remove(d.opts.Paths.HaltedFile())
		}
		d.logf("navette: %s posted %s", item.Key, status)
	}()
}
