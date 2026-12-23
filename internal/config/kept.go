package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const unknownCommand = "job %q: unknown command %q, not defined in %s"

func (l Loader) Restrict(kept *Project) *Project {
	l.snapshot = map[string]*snapshotFile{}
	shared, sharedIssues := l.parseFile(kept.SharedFile, true)
	local, localIssues := l.parseFile(kept.LocalFile, false)
	info, err := os.Stat(kept.Dir)
	readable := err == nil && info.IsDir() && len(sharedIssues) == 0 && len(localIssues) == 0

	restricted := *kept
	restricted.Jobs = nil
	for _, j := range kept.Jobs {
		if readable && !defines(shared, local, j) {
			continue
		}
		job := *j
		if job.DefaultCommand {
			job.CommandName = l.Machine.DefaultCommand
		}
		job.Enabled = job.Enabled && !pausedIn(shared, local, j)
		restricted.Jobs = append(restricted.Jobs, &job)
	}
	return &restricted
}

func (l Loader) Pausable(name, dir string) (func(job string) bool, Issues) {
	l.snapshot = map[string]*snapshotFile{}
	p := &Project{Name: name, Dir: dir, SharedFile: filepath.Join(dir, SharedFileName), LocalFile: filepath.Join(dir, LocalFileName)}
	var issues Issues
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		issues.add(dir, 0, "project directory not found")
		return nil, issues
	}
	local, issues := l.parseFile(p.LocalFile, false)
	if local.Exists || isLink(p.LocalFile) {
		issues = append(issues, l.checkUntracked(p)...)
	}
	shared, sharedIssues := l.parseFile(p.SharedFile, true)
	return func(job string) bool {
		return len(sharedIssues) > 0 || shared.job(job) != nil || local.job(job) != nil
	}, issues
}

func (m *Machine) MissingCommands(p *Project) Issues {
	var issues Issues
	for _, j := range p.Jobs {
		if m.Commands[j.CommandName] == nil {
			issues.add(j.File, j.Line, unknownCommand, j.Name, j.CommandName, m.Path)
		}
	}
	return issues
}

func defines(shared, local *rawFile, kept *Job) bool {
	if kept.Origin == OriginLocal {
		return local.job(kept.Name) != nil
	}
	return shared.job(kept.Name) != nil
}

func pausedIn(shared, local *rawFile, kept *Job) bool {
	if local.pauses(kept.Name) {
		return true
	}
	if kept.Origin == OriginLocal {
		return false
	}
	if slices.Contains(kept.LocalOverrides, "enabled") && (local.enables(kept.Name) || !local.Parsed) {
		return false
	}
	return shared.pauses(kept.Name)
}

func (rf *rawFile) pauses(name string) bool {
	return slices.ContainsFunc(rf.Jobs, func(j *rawJob) bool { return j.Name == name && j.paused() })
}

func (rf *rawFile) enables(name string) bool {
	return slices.ContainsFunc(rf.Jobs, func(j *rawJob) bool {
		_, set := j.Fields["enabled"]
		return j.Name == name && set && !j.paused()
	})
}

func (j *rawJob) paused() bool {
	enabled, set := j.Fields["enabled"]
	return set && strings.EqualFold(enabled.Value, "false")
}
