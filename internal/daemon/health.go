package daemon

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/skelz0r/ags/internal/config"
	"github.com/skelz0r/ags/internal/diff"
	"github.com/skelz0r/ags/internal/notify"
	"github.com/skelz0r/ags/internal/problem"
	"github.com/skelz0r/ags/internal/state"
)

const (
	repairOption  = "Diagnostiquer et corriger"
	muteOption    = "C’est normal pour ce job"
	snoozeOption  = "Rappeler dans 7 jours"
	evidenceShown = 5
	summaryShown  = 100
	evidenceDate  = "02/01 15:04"
)

type healthText struct {
	title, what, why, risk, todo string
}

func healthCondition(p *config.Project, j *config.Job, item notify.NavetteItem, pb problem.Problem) navetteCondition {
	if pb.Kind == problem.CircuitOpen {
		return circuitCondition(p, j, item, pb)
	}
	sig := pb.Kind + ":"
	if pb.Kind == problem.Loop {
		sig += pb.Ref
	}
	fixed, hunks, fixable := "", "", false
	if pb.Kind == problem.SilentSkip && editableFromInbox(j) {
		fixed, hunks, fixable = shownFix(j.Precheck)
	}
	var actions []state.NavetteAction
	item.Target, item.Options, actions = healthActions(p, j, pb, fixed)
	item.Status = navetteUnread
	if len(item.Options) > 0 || pb.Kind == problem.Loop || pb.Kind == problem.PrecheckFlaky {
		item.Status = navetteWaiting
	}
	notice := pb.Kind != problem.Loop && pb.Kind != problem.PrecheckFlaky
	if item.Target == "" {
		fixable = false
	}
	text := healthTexts(j, pb, fixable)
	item.Title = text.title

	var b strings.Builder
	fmt.Fprintf(&b, "**Santé d'une automatisation, pas une tâche** : ags surveille le job planifié %s et y voit un comportement anormal.", inlineCode(j.Key()))
	fmt.Fprintf(&b, "\n\n**Ce qui se passe** : %s\n\n**Pourquoi ça compte** : %s\n\n**Si tu l'ignores** : %s", text.what, text.why, text.risk)
	b.WriteString("\n\n" + evidence(p, pb))
	fmt.Fprintf(&b, "\n\n**À faire** : %s", text.todo)
	if fixable {
		fence := codeFence(hunks)
		fmt.Fprintf(&b, "\n\n%sdiff\n%s%s", fence, hunks, fence)
	}
	if item.Target != "" {
		b.WriteString("\n\n" + healthHelp(fixable, pb.Kind))
	}
	fmt.Fprintf(&b, "\n\nDétails : `ags runs --job %s`. Cet item se ferme tout seul quand le signal disparaît.", j.Name)
	item.Description = b.String()
	return navetteCondition{event: pb.Kind, item: item, sig: sig, since: pb.Since, actions: actions, notice: notice}
}

func shownFix(precheck string) (string, string, bool) {
	fixed, fixable := SilentSkipFix(precheck)
	if !fixable {
		return "", "", false
	}
	hunks := diff.Hunks(precheck, fixed, approvalContext)
	if len(hunks) > approvalDiffMax {
		return "", "", false
	}
	return fixed, hunks, true
}

func editableFromInbox(j *config.Job) bool {
	return j.Shared() && !slices.Contains(j.LocalOverrides, "precheck")
}

func healthTexts(j *config.Job, pb problem.Problem, fixable bool) healthText {
	key := j.Key()
	precheck := "la vérification préalable (precheck)"
	switch pb.Kind {
	case problem.Loop:
		return healthText{
			title: key + " : traite le même élément en boucle, à corriger ?",
			what:  fmt.Sprintf("%d transmissions à l'agent en 7 jours sur le même élément, %s.", pb.Count, inlineCode(pb.Ref)),
			why:   "l'agent ne le règle pas, ou " + precheck + " ne retient pas qu'il est déjà traité : chaque run refait le même travail.",
			risk:  "des sessions d'agent consommées en boucle, jusqu'au coupe-circuit qui arrête les transmissions du job.",
			todo:  "fais retenir au precheck ce qui a déjà été transmis (`AGS_JOB_STATE_DIR`), ou regarde pourquoi l'agent ne règle pas cet élément.",
		}
	case problem.PrecheckFlaky:
		return healthText{
			title: key + " : vérification préalable instable, à fiabiliser ?",
			what:  fmt.Sprintf("%d erreurs de %s en 24 h, même si la dernière est passée.", pb.Count, precheck),
			why:   "à chaque erreur, le job ne tourne pas.",
			risk:  "des runs perdus par intermittence, et une vraie panne qui passe pour une erreur de plus.",
			todo:  "regarde ce qui le fait tomber par moments (réseau, timeout, accès) ; s'il s'agit d'une panne passagère d'un service, fais-le sauter plutôt qu'échouer.",
		}
	case problem.SilentSkip:
		todo := "fais écrire au precheck une ligne qui dit pourquoi il saute (sur stdout), avant son `exit 1`."
		if fixable {
			todo = "approuve le correctif ci-dessous : le precheck écrit une raison avant de sauter, sans rien changer à ce qu'il décide."
		}
		return healthText{
			title: key + " : saute sans dire pourquoi, rien à faire ou plantage ?",
			what:  precheck + " décide de ne pas lancer l'agent (exit 1) sans écrire de raison.",
			why:   "un precheck qui plante sans message donne exactement la même chose : ags ne distingue pas « rien à faire » d'une panne.",
			risk:  "si le precheck est cassé, le job ne tourne plus et personne ne le voit.",
			todo:  todo,
		}
	case problem.SkipWarnings:
		return healthText{
			title: key + " : saute en signalant un problème, à corriger ?",
			what:  fmt.Sprintf("%s saute en signalant : %s", precheck, inlineCode(problem.Warnings(pb.Latest())[0])),
			why:   "tant que ce problème dure, le job ne fait pas son travail.",
			risk:  "le job reste à l'arrêt sans rien remonter d'autre.",
			todo:  "corrige ce que dit l'avertissement.",
		}
	case problem.SlowPrecheck:
		return healthText{
			title: key + " : vérification préalable proche du timeout, l'alléger ?",
			what:  "sur 7 jours, " + precheck + " prend souvent plus de 75 % du temps qui lui est accordé.",
			why:   "au premier ralentissement (réseau, service lent), il dépassera et le job tombera en erreur.",
			risk:  "des erreurs de precheck à venir, et un job qui ne tourne pas ces jours-là.",
			todo:  "allège-le (moins de requêtes, un cache dans `AGS_JOB_STATE_DIR`) ou allonge `precheck_timeout`.",
		}
	}
	return healthText{
		title: fmt.Sprintf("%s : %d transmissions sur %d sans suite, normal ou filtre trop large ?", key, pb.Count, pb.Total),
		what:  fmt.Sprintf("sur 14 jours, %d des %d rapports de l'agent sont bloqués, ou disent « rien à faire » sans expliquer pourquoi : %s lui transmet du travail qu'il ne traite pas.", pb.Count, pb.Total, precheck),
		why:   "chaque transmission lance une session d'agent pour rien, et un vrai blocage se perd dans le bruit.",
		risk:  "des sessions gaspillées ; si l'agent est bloqué (accès, outil), le travail du job ne se fait pas.",
		todo:  "lis les rapports ci-dessus : si l'agent est bloqué, débloque-le ; s'il n'y avait vraiment rien, resserre le precheck pour qu'il ne transmette que ce qui demande une action. Un rapport « rien à faire » qui explique sa conclusion ne compte pas.",
	}
}

func evidence(p *config.Project, pb problem.Problem) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Les runs en cause** (%d) :", len(pb.Runs))
	for _, r := range pb.Runs[:min(len(pb.Runs), evidenceShown)] {
		fmt.Fprintf(&b, "\n- `%s` · %s · %s", r.ID, r.HappenedAt().In(p.Location).Format(evidenceDate), runEvidence(pb.Kind, r))
	}
	if more := len(pb.Runs) - evidenceShown; more > 0 {
		fmt.Fprintf(&b, "\n- et %d autres", more)
	}
	return b.String()
}

func runEvidence(kind string, r *state.Run) string {
	switch kind {
	case problem.SilentSkip:
		if r.SkippedCount > 1 {
			return fmt.Sprintf("sauté %d fois de suite, exit 1, rien écrit", r.SkippedCount)
		}
		return "sauté, exit 1, rien écrit"
	case problem.SkipWarnings:
		return "sauté : " + inlineCode(problem.Warnings(r)[0])
	case problem.SlowPrecheck:
		took, _ := problem.PrecheckDuration(r)
		return "precheck en " + formatTook(took)
	case problem.PrecheckFlaky:
		return "erreur : " + inlineCode(firstLine(r.Reason))
	}
	if r.Report == nil {
		return r.Status
	}
	summary := strings.Join(strings.Fields(r.Report.Summary), " ")
	if summary == "" {
		return reportLabel(r.Report.Status) + ", rapport vide"
	}
	if runes := []rune(summary); len(runes) > summaryShown {
		summary = string(runes[:summaryShown]) + "…"
	}
	return reportLabel(r.Report.Status) + " · « " + summary + " »"
}

func reportLabel(status string) string {
	switch status {
	case state.ReportBlocked:
		return "bloqué"
	case state.ReportNothing:
		return "rien à faire"
	case state.ReportDone:
		return "fait"
	case state.ReportFailed:
		return "échec"
	}
	return status
}

func healthActions(p *config.Project, j *config.Job, pb problem.Problem, fixed string) (string, []string, []state.NavetteAction) {
	action := func(label, kind string) state.NavetteAction {
		return state.NavetteAction{Label: label, Kind: kind, Job: j.Key(), Fingerprint: j.Fingerprint, Run: pb.Latest().ID, Signal: pb.Kind}
	}
	var actions []state.NavetteAction
	if fixed != "" {
		fix := action(fmt.Sprintf("%s (%s)", approveOptionPrefix, pinned(j.Fingerprint)), state.ActionFix)
		fix.Precheck = fixed
		actions = append(actions, fix)
	}
	actions = append(actions, action(repairOption, state.ActionDiagnose), action(signalOption(muteOption, pb.Kind), state.ActionMute),
		action(signalOption(snoozeOption, pb.Kind), state.ActionSnooze), action("", state.ActionDiagnose))
	return dispatchActions(p, actions)
}

func signalOption(label, signal string) string { return label + " (" + signal + ")" }

func healthHelp(fixable bool, signal string) string {
	help := "Depuis l'inbox : "
	if fixable {
		help += fmt.Sprintf("« %s » applique ce correctif au precheck et approuve la nouvelle version, refusé si le job a changé depuis ; ", approveOptionPrefix)
	}
	return help + fmt.Sprintf("« %s », avec un texte libre si tu veux, lance une session qui cherche la cause et corrige le job, un changement repassant par ton approbation ; « %s » coupe ce signal pour ce job et ferme l'item (`ags unmute` le rétablit) ; pour en donner la raison, écris-la plutôt en texte libre (« normal : … ») ; « %s » ferme l'item et le ramène dans une semaine si le signal est toujours là.",
		repairOption, signalOption(muteOption, signal), signalOption(snoozeOption, signal))
}

func machineHealthCondition(st *state.State) (navetteCondition, bool) {
	findings := problem.MachineFindings(st.Daemon)
	if len(findings) == 0 {
		return navetteCondition{}, false
	}
	sort.Slice(findings, func(a, b int) bool { return findings[a].Kind < findings[b].Kind })
	var kinds, lines []string
	for _, f := range findings {
		kinds = append(kinds, f.Kind)
		lines = append(lines, "- "+f.Detail)
	}
	return navetteCondition{
		event:  eventHealth,
		sig:    eventHealth + ":" + strings.Join(kinds, ","),
		notice: true,
		item: notify.NavetteItem{
			Key:         navetteHealthKey,
			Title:       "ags : santé du daemon",
			Status:      navetteUnread,
			Description: "Le daemon tourne, mais dans de mauvaises conditions :\n\n" + strings.Join(lines, "\n") + "\n\n`ags doctor` refait ces vérifications. Cet item se ferme tout seul une fois corrigé.",
		},
	}, true
}

const (
	resumeOption = "Reprendre"
	raiseOption  = "Relever le plafond"
)

func circuitCondition(p *config.Project, j *config.Job, item notify.NavetteItem, pb problem.Problem) navetteCondition {
	key := j.Key()
	item.Title, item.Status = key+" : coupe-circuit ouvert", navetteWaiting
	action := func(label, kind string) state.NavetteAction {
		return state.NavetteAction{Label: label, Kind: kind, Job: key, Fingerprint: j.Fingerprint, Run: pb.Latest().ID}
	}
	offered := []state.NavetteAction{action(resumeOption, state.ActionResume)}
	if j.MaxHandoffs == 0 {
		offered = append(offered, action(raiseOption, state.ActionRaise))
	}
	var actions []state.NavetteAction
	item.Target, item.Options, actions = dispatchActions(p, append(offered, action(diagnoseOption, state.ActionDiagnose), action("", state.ActionDiagnose)))
	var b strings.Builder
	fmt.Fprintf(&b, "**Coupe-circuit ouvert** le %s : le job a atteint son plafond de transmissions sur 24 h. Le daemon lance toujours le precheck, mais ne transmet plus rien : chaque occurrence qui trouve du travail est enregistrée `skipped (circuit open)`, sans valider son état préparé, pour que ce travail soit retrouvé à la reprise.",
		pb.Since.In(p.Location).Format(timeLayout))
	fmt.Fprintf(&b, "\n\n**À faire** : comprends pourquoi il s'est emballé (un item qui revient, un precheck qui ne retient pas ce qu'il a transmis), corrige-le, puis `ags resume %s` le referme et recompte à partir de là. Si ce rythme est voulu, fixe `max_handoffs_per_day` dans la config du job.", key)
	if item.Target != "" {
		fmt.Fprintf(&b, " Depuis l'inbox : « %s » referme le coupe-circuit ;", resumeOption)
		if j.MaxHandoffs == 0 {
			fmt.Fprintf(&b, " « %s » double le plafond et reprend ;", raiseOption)
		}
		fmt.Fprintf(&b, " « %s », avec un texte libre si tu veux, lance une session qui cherche la cause.", diagnoseOption)
	}
	fmt.Fprintf(&b, "\n\nDétails : `ags runs --job %s`. Cet item se ferme quand le coupe-circuit est refermé.", j.Name)
	item.Description = b.String()
	return navetteCondition{event: pb.Kind, item: item, sig: fmt.Sprintf("%s:%d", pb.Kind, pb.Since.Unix()), since: pb.Since, actions: actions}
}

func (d *Daemon) healthResolution(j *config.Job, signal string, now time.Time) string {
	gone := "Plus rien à signaler : le signal n'est plus là."
	st, err := d.store.Read()
	if err != nil {
		return gone
	}
	h, found := st.Holds[state.SignalKey(j.Key(), signal)]
	if !found || !h.Holds(now, h.At) {
		return gone
	}
	switch h.Kind {
	case state.HoldMuted:
		reason := "aucune raison donnée"
		if h.Reason != "" {
			reason = "raison : « " + h.Reason + " »"
		}
		return fmt.Sprintf("Signal coupé pour ce job (%s). `ags unmute %s %s` le rétablit.", reason, j.Key(), signal)
	case state.HoldSnoozed:
		loc := time.Local
		if lp, ok := d.projects[j.Project]; ok && lp.project != nil {
			loc = lp.project.Location
		}
		return fmt.Sprintf("Rappel le %s, si le signal est toujours là.", h.Until.In(loc).Format(evidenceDate))
	}
	return "Correctif appliqué au precheck : l'item revient si le prochain skip est encore muet."
}
