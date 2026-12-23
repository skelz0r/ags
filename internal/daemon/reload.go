package daemon

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/skelz0r/ags/internal/config"
	"github.com/skelz0r/ags/internal/state"
)

func signature(files []string) string {
	var b strings.Builder
	for _, f := range files {
		if info, err := os.Stat(f); err == nil {
			fmt.Fprintf(&b, "%s:%d:%d;", f, info.ModTime().UnixNano(), info.Size())
		} else {
			fmt.Fprintf(&b, "%s:-;", f)
		}
	}
	return b.String()
}

type loadError struct {
	key     string
	message string
}

func (d *Daemon) reload() {
	d.pendingErrors = nil
	d.trackedLocal = map[string]string{}
	if sig := signature([]string{d.opts.Paths.MachineConfig()}); sig != d.machineSig || d.machine == nil {
		d.machineSig = sig
		m, issues := config.LoadMachine(d.opts.Paths.MachineConfig())
		switch {
		case len(issues) == 0, d.machine == nil:
			d.setMachine(m)
		}
		d.machineError = ""
		if len(issues) > 0 {
			d.machineError = issues.Error()
		}
	}
	if d.machineError != "" {
		d.pendingErrors = append(d.pendingErrors, loadError{machineKey, d.machineError})
	}

	reg, err := config.LoadRegistry(d.opts.Paths.Registry())
	if err != nil {
		d.pendingErrors = append(d.pendingErrors, loadError{registryKey, err.Error()})
		reg = &config.Registry{}
		for _, name := range d.projectNames() {
			reg.Add(d.projects[name].entry)
		}
	}
	seen := map[string]bool{}
	for _, entry := range reg.Projects {
		seen[entry.Name] = true
		lp := d.projects[entry.Name]
		if lp == nil || lp.entry.Path != entry.Path {
			lp = &loadedProject{entry: entry}
			d.projects[entry.Name] = lp
		}
		files := append([]string{entry.Path + "/" + config.SharedFileName, entry.Path + "/" + config.LocalFileName}, lp.sources...)
		git := config.LocalFileSignature(entry.Path)
		sig := signature(files) + git
		if sig == lp.signature && lp.machine == d.machine && lp.err == "" {
			continue
		}
		loader := config.Loader{Machine: d.machine, SkipIgnoreCheck: true}
		p, issues := loader.Load(entry.Name, entry.Path)
		if sum := issues.TrackedLocalSum(); sum != "" {
			d.trackedLocal[filepath.Join(entry.Path, config.LocalFileName)] = sum
		}
		if p != nil && p.LocalSum != "" {
			if st, err := d.store.Read(); err != nil {
				issues = config.Issues{{File: d.opts.Paths.StateFile(), Message: err.Error()}}
			} else {
				d.restoreLost(st, st.Daemon.LastTick)
				issues = st.CheckLocal(p)
			}
		}
		lp.deferred = issues.Transient()
		if lp.deferred {
			lp.signature = ""
			lp.restrict(loader)
			continue
		}
		if len(issues) > 0 {
			lp.restrict(loader)
			lp.err = lp.withMissingCommands(issues.Error(), d.machine)
			d.pendingErrors = append(d.pendingErrors, loadError{entry.Name, lp.err})
		} else {
			lp.err = ""
			lp.project = p
			lp.unmarked = true
			lp.sources = p.Sources
		}
		lp.signature, lp.machine = sig, d.machine
	}
	for name := range d.projects {
		if !seen[name] {
			delete(d.projects, name)
		}
	}
	d.publishService()
}

func (d *Daemon) setMachine(m *config.Machine) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.machine = m
}

func (d *Daemon) publishService() {
	current := map[string]service{}
	for name, lp := range d.projects {
		current[name] = service{path: lp.entry.Path, project: lp.project}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.service = current
}

func (lp *loadedProject) restrict(loader config.Loader) {
	if lp.project != nil {
		lp.project = loader.Restrict(lp.project)
	}
}

func (lp *loadedProject) withMissingCommands(message string, m *config.Machine) string {
	if lp.project == nil {
		return message
	}
	var missing strings.Builder
	for _, issue := range m.MissingCommands(lp.project) {
		if !strings.Contains(message, issue.Message) {
			fmt.Fprintf(&missing, "%s\n", issue)
		}
	}
	return missing.String() + message
}

func (d *Daemon) restoreLost(st *state.State, last time.Time) {
	if last.Equal(d.saved.tick) {
		return
	}
	maps.Copy(st.SharedJobs, d.saved.shared)
	for path, sums := range d.saved.refused {
		for _, sum := range sums {
			st.RefuseLocal(path, sum)
		}
	}
}

func (d *Daemon) recordOrigins(st *state.State) {
	for path, sum := range d.trackedLocal {
		st.RefuseLocal(path, sum)
	}
	for _, lp := range d.projects {
		if lp.unmarked {
			st.MarkShared(lp.project)
		}
	}
}

func (d *Daemon) recordConfigErrors(st *state.State, now time.Time, notes *[]note) {
	current := map[string]bool{}
	for _, e := range d.pendingErrors {
		current[e.key] = true
		if st.ConfigErrors[e.key].Message == e.message {
			continue
		}
		st.ConfigErrors[e.key] = state.ConfigError{Message: e.message, Since: now}
		d.logf("config error in %s: %s", e.key, e.message)
		*notes = append(*notes, note{"invalid", "ags: invalid config for " + e.key, firstLine(e.message)})
	}
	for key := range st.ConfigErrors {
		if lp := d.projects[key]; !current[key] && (lp == nil || !lp.deferred) {
			delete(st.ConfigErrors, key)
			d.logf("config of %s fixed", key)
		}
	}
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
