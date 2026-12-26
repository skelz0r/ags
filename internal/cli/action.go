package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/skelz0r/ags/internal/config"
	"github.com/skelz0r/ags/internal/diff"
	"github.com/skelz0r/ags/internal/pane"
	"github.com/skelz0r/ags/internal/state"
)

type actionView struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Kind     string `json:"kind"`
	Job      string `json:"job"`
	Approved bool   `json:"approved,omitempty"`
	Brief    string `json:"brief,omitempty"`
}

func (a *App) action(args []string) (result, error) {
	f := newFlags("action")
	label := f.String("label", "", "")
	freeText := f.Bool("free-text", false, "")
	reason := f.String("reason", "", "")
	if err := f.parse(args, 1, 1); err != nil {
		return result{}, err
	}
	key := f.positional[0]
	if *freeText == (*label != "") {
		return result{}, usageError("usage: ags %s: the label of the option, or --free-text, nothing run", commands["action"].summary)
	}
	store, err := a.store()
	if err != nil {
		return result{}, err
	}
	st, err := store.Read()
	if err != nil {
		return result{}, err
	}
	if m, issues := a.loadMachine(); len(issues) == 0 && !m.HasChannel(config.ChannelNavette) {
		a.recordPane(store, key, state.NavetteAction{}, true)
		if _, offered := st.Navette[key].Action(*label); offered {
			repostAfter(store, key, time.Time{})
		}
		return result{}, failure(CodeStale, "the navette channel is off in %s: nothing run", a.paths.MachineConfig())
	}
	item, open := st.Navette[key]
	if !open {
		a.recordPane(store, key, state.NavetteAction{}, true)
		return result{}, failure(CodeNotFound, "ags has no open inbox item %s: nothing run", key)
	}
	act, offered := item.Action(*label)
	if !offered {
		a.recordPane(store, key, state.NavetteAction{}, true)
		if *freeText {
			return result{}, failure(CodeNotFound, "ags takes no free text on %s: nothing run", key)
		}
		return result{}, failure(CodeNotFound, "ags does not offer %q on %s: nothing run", *label, key)
	}
	t, err := a.resolve(act.Job, true)
	if err != nil {
		a.recordPane(store, key, act, true)
		repostAfter(store, key, time.Time{})
		return result{}, failure(CodeStale, "%s cannot be loaded, nothing run: %v", act.Job, err)
	}
	current := t.job.Fingerprint
	if act.Kind == state.ActionApprove {
		current = st.Review(t.job).Fingerprint
	}
	if current != act.Fingerprint {
		a.recordPane(store, key, act, true)
		return result{}, failure(CodeStale, "%s changed since the item offered this action: nothing run, the daemon posts the item again", act.Job)
	}
	if *reason != "" && act.Kind != state.ActionMute {
		return result{}, usageError("usage: --reason goes with the option that mutes a signal only, nothing run")
	}
	if len(*reason) > reasonLimit {
		return result{}, usageError("--reason is %d bytes, over %d: a sentence, nothing run", len(*reason), reasonLimit)
	}
	leave := handsOff(a.recordPane(store, key, act, false))
	view := actionView{Key: key, Label: *label, Kind: act.Kind, Job: act.Job}
	switch act.Kind {
	case state.ActionApprove:
		if !st.Approved(t.job) {
			if err := approveJobs(store, []*config.Job{t.job}, a.Now()); err != nil {
				return result{}, err
			}
		}
		view.Approved = true
		view.Brief = fmt.Sprintf("approved %s: nothing left to do in this session.\n%s", act.Job, leave)
		return result{data: view, text: view.Brief}, nil
	case state.ActionIterate:
		view.Brief = iterateBrief(key, act.Job, *label) + "\n" + leave
		repostAfter(store, key, a.Now())
		return result{data: view, text: view.Brief}, nil
	case state.ActionDiagnose:
		view.Brief = diagnoseBrief(key, act, *label, item) + "\n" + leave
		repostAfter(store, key, a.Now())
		return result{data: view, text: view.Brief}, nil
	case state.ActionAnswer:
		view.Brief = answerBrief(key, act) + "\n" + leave
		repostAfter(store, key, a.Now())
		return result{data: view, text: view.Brief}, nil
	case state.ActionResume, state.ActionRaise:
		closed, err := closeCircuits(store, []*config.Job{t.job}, a.Now(), act.Kind == state.ActionRaise)
		if err != nil {
			return result{}, err
		}
		repostAfter(store, key, time.Time{})
		text := "no open circuit on " + act.Job
		if len(closed) > 0 {
			text = strings.Join(closed, "\n")
		}
		view.Brief = text + "\n" + leave
		return result{data: view, text: view.Brief}, nil
	case state.ActionMute, state.ActionSnooze:
		hold := state.SignalHold{Kind: state.HoldMuted, At: a.Now(), Reason: strings.TrimSpace(*reason)}
		text := fmt.Sprintf("muted %s on %s: ags unmute %s %s brings the signal back", act.Signal, act.Job, act.Job, act.Signal)
		if act.Kind == state.ActionSnooze {
			hold = state.SignalHold{Kind: state.HoldSnoozed, At: a.Now(), Until: a.Now().In(t.project.Location).AddDate(0, 0, SignalSnoozeDays)}
			text = fmt.Sprintf("snoozed %s on %s until %s: the daemon posts the item again then if the signal is still there", act.Signal, act.Job, hold.Until.Local().Format(time.RFC3339))
		}
		if err := store.Update(func(st *state.State) error {
			st.Hold(act.Job, act.Signal, hold)
			return nil
		}); err != nil {
			return result{}, err
		}
		repostAfter(store, key, time.Time{})
		view.Brief = text + "\n" + leave
		return result{data: view, text: view.Brief}, nil
	case state.ActionFix:
		brief, approved, err := a.applyFix(store, t, act, leave)
		if err != nil {
			return result{}, err
		}
		repostAfter(store, key, time.Time{})
		view.Approved, view.Brief = approved, brief
		return result{data: view, text: brief}, nil
	case state.ActionRerun:
		res, err := a.runJob([]string{act.Job})
		posted := time.Time{}
		if run, ran := res.data.(RunView); ran && item.Offers(state.ActionAnswer) && run.awaitsItsReport() {
			posted = a.Now()
		}
		repostAfter(store, key, posted)
		fmt.Fprintln(a.Stderr, leave)
		return res, err
	}
	return result{}, failure(CodeStale, "action %q of %s is unknown to this ags: nothing run", act.Kind, key)
}

const SignalSnoozeDays = 7

func handsOff(recorded bool) string {
	if !recorded {
		return "Do not archive nor repost the inbox item: the daemon closes it once resolved, or posts it again."
	}
	return "Do not archive nor repost the inbox item, and do not close this tab: the daemon closes the item once resolved, or posts it again, then closes this tab once this session is idle."
}

func (a *App) recordPane(store *state.Store, key string, act state.NavetteAction, refused bool) bool {
	p, found, err := pane.Muxes{Getenv: a.Getenv}.Current(context.Background())
	if err != nil {
		fmt.Fprintf(a.Stderr, "ags: this pane is not recorded, the daemon will not close it: %s\n", diff.VisibleLine(err.Error()))
		return false
	}
	if !found {
		return false
	}
	p.Item, p.Fingerprint, p.Run, p.At = key, act.Fingerprint, act.Run, a.Now()
	if refused {
		p.ResolvedAt = p.At
	}
	err = store.Update(func(st *state.State) error {
		stillAtWork := func(known state.DispatchedPane) bool {
			return known.Mux == p.Mux && known.ID == p.ID && known.Identity == p.Identity && known.Item == key && known.ResolvedAt.IsZero()
		}
		if refused && slices.ContainsFunc(st.Panes, stillAtWork) {
			return nil
		}
		st.Panes = append(st.Panes, p)
		return nil
	})
	return err == nil
}

func (a *App) applyFix(store *state.Store, t *target, act state.NavetteAction, leave string) (string, bool, error) {
	j := t.job
	if !j.Shared() || slices.Contains(j.LocalOverrides, "precheck") {
		return "", false, failure(CodeStale, "the precheck of %s no longer comes from %s: nothing run", act.Job, t.project.SharedFile)
	}
	st, err := store.Read()
	if err != nil {
		return "", false, err
	}
	wasApproved := st.Approved(j)
	if _, err := a.writeEdit(t, t.project.SharedFile, config.SetJobField(j.Name, "precheck", act.Precheck)); err != nil {
		return "", false, err
	}
	reloaded, err := a.resolve(act.Job, true)
	if err != nil {
		return "", false, failure(CodeStale, "%s cannot be loaded after its fix: %v", act.Job, err)
	}
	fixed := reloaded.job
	if fixed.Precheck != act.Precheck {
		return "", false, failure(CodeStale, "%s did not take the fixed precheck: check %s", act.Job, t.project.SharedFile)
	}
	approve := wasApproved && fixed.DiffersOnlyByPrecheck(j)
	if approve {
		if err := approveJobs(store, []*config.Job{fixed}, a.Now()); err != nil {
			return "", false, err
		}
	}
	if err := store.Update(func(st *state.State) error {
		st.Hold(act.Job, act.Signal, state.SignalHold{Kind: state.HoldFixed, At: a.Now()})
		return nil
	}); err != nil {
		return "", false, err
	}
	approved := "approved the new version"
	switch {
	case !wasApproved:
		approved = "the job was not approved before, so its new version waits for ags approve"
	case !approve:
		approved = "something else in the job changed meanwhile, so its new version waits for ags approve"
	}
	return fmt.Sprintf(`fixed the precheck of %s in %s, %s.
Commit that file alone if the project's rules say so (git status first, never other changes), with a message such as "Make the precheck of %s say why it skips".
%s`, act.Job, t.project.SharedFile, approved, j.Name, leave), approve, nil
}

func iterateBrief(key, job, label string) string {
	if label != "" {
		return fmt.Sprintf("Iterate on %s: the option came without text, ask what to change in its prompt, precheck, command or approved files with navette ask --key %s, then follow the free-text case of the ags-config skill.", job, key)
	}
	return fmt.Sprintf(`Iterate on %s: change its prompt, precheck, command or approved files as the free text of the action says, following the ags-config skill, in the shared .ags.yml or the files its approve_files lists only (ags validate until it passes, the project's rules for committing that file).
Never write .ags.local.yml from this session: what it overrides runs without approval, so an order from the inbox could run what nobody reviewed. A text asking for it: say so with navette ask --key %s and change nothing.
Never approve the new version: the daemon posts its diff on the same item for the user to approve.`, job, key)
}

func diagnoseBrief(key string, act state.NavetteAction, label string, item state.NavetteItem) string {
	check := "ags run " + act.Job
	for _, other := range item.Actions {
		if other.Kind == state.ActionRerun && other.Label != "" {
			check = fmt.Sprintf("ags action %s --label %q", key, other.Label)
		}
	}
	symptom := "stopped working"
	if item.Offers(state.ActionAnswer) {
		symptom = "ran but its agent reported that it could not finish"
	}
	asked := "the free text of the action says what to look at first"
	if label != "" {
		asked = "no text came with the option: diagnose from the run"
	}
	return fmt.Sprintf(`Diagnose why %[1]s %[7]s, %[3]s: load the ags-doctor skill and start from its run, ags show %[2]s.
A fix in the job (its precheck, prompt or command, or a file of its approve_files) goes in the shared .ags.yml or that file only, never .ags.local.yml, and is never approved here: the daemon posts it on this item for the user to approve.
A fix outside the job (an access, a network, another script of the project): once done, run %[5]s to check it, the daemon updates the item with the result.
Nothing to fix from here (a credential only the user has): say what they must do with navette ask --key %[4]s.%[6]s`, act.Job, act.Run, asked, key, check, muteHint(key, label, item), symptom)
}

func answerBrief(key string, act state.NavetteAction) string {
	return fmt.Sprintf(`Carry on the work of %[1]s: its agent reported that it could not finish, and the free text of the action is the user's answer to that report.
Read the run first, ags show %[2]s: its prompt is the work asked, its report says what the agent waits for or failed on. Both give the context, the free text is the order: do what it says, not more.
Then settle the report, or the item comes back:
- by default, finish the work of that run here, as its prompt asks, or drop it if the answer says so: ags report %[2]s --status done (or nothing, or failed) --summary '<what was done or decided>' [--ref <commit, pull request or URL>] replaces the report of the agent. Never done for work left undone.
- only when the answer asks for a new run: ags run %[1]s starts the job over, without this answer in its prompt. Its precheck may not hand over again what that run already received (when it keeps a state): the new run can then skip, or take other work and close this item. A run that is skipped or refused did nothing: say why, do not work around it.
- the answer changes the job (its precheck, prompt or command, or a file of its approve_files): in the shared .ags.yml or that file only, never .ags.local.yml, and never approved here: the daemon asks the user to approve it.
The answer leaves a choice open, or does not fit the report: ask with navette ask --key %[3]s before acting.`, act.Job, act.Run, key)
}

func muteHint(key, label string, item state.NavetteItem) string {
	if label != "" {
		return ""
	}
	for _, other := range item.Actions {
		if other.Kind == state.ActionMute && other.Label != "" {
			return fmt.Sprintf(`
Before diagnosing: if the free text only says the signal %s is normal or expected for this job (« c'est normal », « faux positif », a reason why), do not diagnose: run ags action %s --label %q --reason '<that reason, one sentence, without single quotes>', which mutes that signal, and nothing else. A text about another signal than %[1]s: the item moved on since it was written, mute nothing and say so.`, other.Signal, key, other.Label)
		}
	}
	return ""
}

func repostAfter(store *state.Store, key string, posted time.Time) {
	store.Update(func(st *state.State) error {
		if item, open := st.Navette[key]; open {
			item.Description, item.PostedAt = "", posted
			st.Navette[key] = item
		}
		return nil
	})
}

func closeCircuits(store *state.Store, jobs []*config.Job, now time.Time, raise bool) ([]string, error) {
	var lines []string
	err := store.Update(func(st *state.State) error {
		for _, j := range jobs {
			c := st.Circuits[j.Key()]
			if c == nil || !c.Open {
				continue
			}
			if raise && j.MaxHandoffs > 0 {
				lines = append(lines, fmt.Sprintf("%s takes its ceiling from max_handoffs_per_day: %d in its config, change it there; the circuit stays open", j.Key(), j.MaxHandoffs))
				continue
			}
			c.Open = false
			if raise {
				c.Raised = 2 * c.Ceiling
				lines = append(lines, fmt.Sprintf("closed the circuit of %s, ceiling raised from %d to %d hand-offs a day", j.Key(), c.Ceiling, c.Raised))
				continue
			}
			c.ResumedAt = now
			lines = append(lines, "closed the circuit of "+j.Key()+", hand-offs counted again from now")
		}
		return nil
	})
	return lines, err
}
