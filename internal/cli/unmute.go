package cli

import (
	"fmt"
	"sort"
	"strings"

	"github.com/skelz0r/ags/internal/state"
)

type holdView struct {
	Job    string `json:"job"`
	Signal string `json:"signal"`
	state.SignalHold
}

func (a *App) unmute(args []string) (result, error) {
	f := newFlags("unmute")
	list := f.Bool("list", false, "")
	if err := f.parse(args, 0, 2); err != nil {
		return result{}, err
	}
	if *list == (len(f.positional) > 0) {
		return result{}, usageError("usage: ags %s", commands["unmute"].summary)
	}
	job, signal := "", ""
	if !*list {
		t, err := a.resolve(f.positional[0], true)
		if err != nil {
			return result{}, err
		}
		job = t.job.Key()
		if len(f.positional) == 2 {
			signal = f.positional[1]
		}
	}
	store, err := a.store()
	if err != nil {
		return result{}, err
	}
	var views []holdView
	err = store.Update(func(st *state.State) error {
		for key, h := range st.Holds {
			heldJob, heldSignal, _ := strings.Cut(key, ":")
			mine := heldJob == job && (signal == "" || heldSignal == signal)
			if h.Kind == state.HoldFixed || !h.Holds(a.Now(), h.At) {
				if mine {
					delete(st.Holds, key)
				}
				continue
			}
			if !*list && !mine {
				continue
			}
			views = append(views, holdView{Job: heldJob, Signal: heldSignal, SignalHold: h})
			if !*list {
				delete(st.Holds, key)
			}
		}
		return nil
	})
	if err != nil {
		return result{}, err
	}
	sort.Slice(views, func(i, j int) bool { return views[i].Job+views[i].Signal < views[j].Job+views[j].Signal })
	var lines []string
	for _, v := range views {
		line := fmt.Sprintf("%s %s: %s since %s", v.Job, v.Signal, v.Kind, v.At.Local().Format("2006-01-02 15:04"))
		if v.Kind == state.HoldSnoozed {
			line += ", until " + v.Until.Local().Format("2006-01-02 15:04")
		}
		if v.Reason != "" {
			line += " (" + oneLine(v.Reason) + ")"
		}
		if !*list {
			line = "unmuted " + line
		}
		lines = append(lines, line)
	}
	text := strings.Join(lines, "\n")
	if text == "" {
		text = "no muted nor snoozed signal"
	}
	return result{data: views, text: text}, nil
}
