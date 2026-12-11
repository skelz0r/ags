package daemon

import (
	"context"
	"time"

	"github.com/skelz0r/ags/internal/pane"
	"github.com/skelz0r/ags/internal/state"
)

const PaneGiveUp = 12 * time.Hour

type PaneCloser interface {
	Close(ctx context.Context, p state.DispatchedPane, now time.Time) (pane.Outcome, error)
}

func (d *Daemon) closePanes(now time.Time) {
	if d.opts.Panes == nil {
		return
	}
	if st, err := d.store.Read(); err != nil || len(st.Panes) == 0 {
		return
	}
	var resolved []state.DispatchedPane
	err := d.store.Update(func(st *state.State) error {
		for i, p := range st.Panes {
			if !p.Resolved(st) {
				continue
			}
			if p.ResolvedAt.IsZero() {
				st.Panes[i].ResolvedAt = now
			}
			resolved = append(resolved, st.Panes[i])
		}
		return nil
	})
	if err != nil || len(resolved) == 0 {
		return
	}
	d.mu.Lock()
	idle := !d.panesBusy
	if idle {
		d.panesBusy = true
	}
	d.mu.Unlock()
	if !idle {
		return
	}
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		defer func() {
			d.mu.Lock()
			d.panesBusy = false
			d.mu.Unlock()
		}()
		var done []state.DispatchedPane
		for _, p := range resolved {
			outcome, err := d.opts.Panes.Close(d.ctx, p, now)
			switch {
			case err == nil && outcome == pane.Closed:
				d.logf("panes: closed %s pane %s of %s", p.Mux, p.ID, p.Item)
			case err == nil && outcome == pane.Gone:
				d.logf("panes: %s pane %s of %s already gone or reused, left alone", p.Mux, p.ID, p.Item)
			case now.Sub(p.ResolvedAt) >= PaneGiveUp && err != nil:
				d.logf("panes: gave up closing %s pane %s of %s %s after its item was resolved: %v", p.Mux, p.ID, p.Item, PaneGiveUp, err)
			case now.Sub(p.ResolvedAt) >= PaneGiveUp:
				d.logf("panes: gave up closing %s pane %s of %s, still busy %s after its item was resolved", p.Mux, p.ID, p.Item, PaneGiveUp)
			default:
				continue
			}
			done = append(done, p)
		}
		if len(done) == 0 {
			return
		}
		d.store.Update(func(st *state.State) error {
			kept := st.Panes[:0]
			for _, p := range st.Panes {
				if !containsPane(done, p) {
					kept = append(kept, p)
				}
			}
			st.Panes = kept
			return nil
		})
	}()
}

func containsPane(panes []state.DispatchedPane, p state.DispatchedPane) bool {
	for _, q := range panes {
		if q.Same(p) {
			return true
		}
	}
	return false
}
