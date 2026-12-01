package daemon

import (
	"fmt"
	"sort"
	"strings"

	"github.com/skelz0r/ags/internal/config"
	"github.com/skelz0r/ags/internal/notify"
	"github.com/skelz0r/ags/internal/problem"
	"github.com/skelz0r/ags/internal/state"
)

func healthCondition(p *config.Project, j *config.Job, item notify.NavetteItem, pb problem.Problem) navetteCondition {
	key := j.Key()
	sig := pb.Kind + ":"
	item.Status = navetteWaiting
	var what, todo string
	switch pb.Kind {
	case problem.CircuitOpen:
		return circuitCondition(p, j, item, pb)
	case problem.Loop:
		item.Title = key + " tourne sur le même item"
		sig += pb.Ref
		what = fmt.Sprintf("**Même item en boucle** : %d transmissions sur %s en 7 jours.", pb.Count, inlineCode(pb.Ref))
		todo = "le precheck revoit cet item à chaque run : l'agent ne le règle pas, ou le precheck ne le note pas comme traité. Fais-le retenir ce qui a déjà été transmis (`AGS_JOB_STATE_DIR`)."
	case problem.PrecheckFlaky:
		item.Title = key + " : precheck instable"
		what = fmt.Sprintf("**Precheck instable** : %d erreurs de precheck en 24 h, même si le dernier est passé. Dernière : %s.", pb.Count, inlineCode(firstLine(pb.Latest().Reason)))
		todo = "regarde ce qui le fait tomber par moments (réseau, timeout, accès) ; s'il s'agit d'une panne passagère d'un service, fais-le sauter plutôt qu'échouer."
	default:
		item.Status = navetteUnread
		what, todo = advisoryText(j, pb)
		item.Title = key + " : " + advisoryTitle(pb.Kind)
	}
	var actions []state.NavetteAction
	item.Target, item.Options, actions = diagnoseActions(p, j, pb.Latest())
	help := ""
	if item.Target != "" {
		help = fmt.Sprintf(" Depuis l'inbox : « %s », avec un texte libre si tu veux, lance une session qui cherche la cause et corrige le job, un changement repassant par son approbation.", diagnoseOption)
	}
	item.Description = fmt.Sprintf("%s\n\n**À faire** : %s%s\n\nDétails : `ags show %s`, `ags runs --job %s`. Cet item se ferme tout seul quand le signal disparaît.",
		what, todo, help, pb.Latest().ID, j.Name)
	return navetteCondition{event: pb.Kind, item: item, sig: sig, since: pb.Since, actions: actions}
}

func advisoryTitle(kind string) string {
	switch kind {
	case problem.SilentSkip:
		return "skips sans raison"
	case problem.SkipWarnings:
		return "skips avec avertissements"
	case problem.SlowPrecheck:
		return "precheck proche du timeout"
	}
	return "rapports sans suite"
}

func advisoryText(j *config.Job, pb problem.Problem) (what, todo string) {
	switch pb.Kind {
	case problem.SilentSkip:
		return "**Skip sans raison** : le precheck saute avec exit 1 sans rien écrire sur stdout. Un precheck qui plante sans message donnerait la même chose, et passerait inaperçu.",
			"fais écrire au precheck pourquoi il saute (une ligne sur stdout) avant son `exit 1`."
	case problem.SkipWarnings:
		return fmt.Sprintf("**Skips avec avertissements** : le precheck saute en signalant un problème : %s", inlineCode(problem.Warnings(pb.Latest())[0])),
			"corrige ce que dit l'avertissement : tant qu'il dure, le job saute sans rien remonter d'autre."
	case problem.SlowPrecheck:
		return "**Precheck lent** : sur 7 jours, il dépasse souvent 75 % de son timeout. Il finira en `precheck_error` au premier ralentissement.",
			"allège-le (moins de requêtes, un cache dans `AGS_JOB_STATE_DIR`) ou allonge `precheck_timeout`."
	}
	return fmt.Sprintf("**Rapports sans suite** : %s.", pb.Detail),
		"resserre le precheck pour qu'il ne transmette que ce que l'agent peut traiter."
}

func diagnoseActions(p *config.Project, j *config.Job, last *state.Run) (string, []string, []state.NavetteAction) {
	action := func(label string) state.NavetteAction {
		return state.NavetteAction{Label: label, Kind: state.ActionDiagnose, Job: j.Key(), Fingerprint: j.Fingerprint, Run: last.ID}
	}
	return dispatchActions(p, []state.NavetteAction{action(diagnoseOption), action("")})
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
		event: eventHealth,
		sig:   eventHealth + ":" + strings.Join(kinds, ","),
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
