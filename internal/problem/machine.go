package problem

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/skelz0r/ags/internal/buildinfo"
	"github.com/skelz0r/ags/internal/state"
)

const (
	StaleDaemon = "stale_daemon"
	SeveralAgs  = "several_ags"
	NoSSHAgent  = "no_ssh_agent"
)

type Finding struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
}

func MachineFindings(d state.Daemon) []Finding {
	if d.Executable == "" {
		return nil
	}
	found := DaemonEnv(d.Env)
	if f, ok := StaleBuild(d); ok {
		found = append(found, f)
	}
	if f, ok := SeveralExecutables(d.Env["PATH"], "ags"); ok {
		found = append(found, f)
	}
	return found
}

func DaemonEnv(env map[string]string) []Finding {
	var found []Finding
	if env["SSH_AUTH_SOCK"] == "" {
		found = append(found, Finding{NoSSHAgent, "the daemon has no SSH_AUTH_SOCK: a precheck or command that uses git or ssh fails with Permission denied (publickey)"})
	}
	return found
}

func StaleBuild(d state.Daemon) (Finding, bool) {
	if d.Executable == "" {
		return Finding{}, false
	}
	installed := buildinfo.FileRevision(d.Executable)
	rebuilt := !d.BuiltAt.IsZero() && !buildinfo.ModTime(d.Executable).Equal(d.BuiltAt)
	if installed == d.Revision && !rebuilt || installed == "" && !rebuilt {
		return Finding{}, false
	}
	return Finding{StaleDaemon, fmt.Sprintf("the daemon runs build %s, %s was rebuilt since (now %s): restart it with ags install", short(d.Revision), d.Executable, short(installed))}, true
}

func short(revision string) string {
	if len(revision) > 12 && !strings.HasPrefix(revision, "v") {
		return revision[:12]
	}
	return revision
}

func SeveralExecutables(path, name string) (Finding, bool) {
	var found []string
	seen := map[string]bool{}
	for _, dir := range filepath.SplitList(path) {
		if !filepath.IsAbs(dir) {
			continue
		}
		file := filepath.Join(dir, name)
		info, err := os.Stat(file)
		if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			continue
		}
		resolved, err := filepath.EvalSymlinks(file)
		if err != nil {
			resolved = file
		}
		if !seen[resolved] {
			seen[resolved] = true
			found = append(found, file)
		}
	}
	if len(found) < 2 {
		return Finding{}, false
	}
	return Finding{SeveralAgs, fmt.Sprintf("%d %s binaries in the daemon's PATH (%s), the first wins: remove the others so the daemon and your shell run the same build", len(found), name, strings.Join(found, ", "))}, true
}
