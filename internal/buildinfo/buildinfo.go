package buildinfo

import (
	"debug/buildinfo"
	"os"
	"path/filepath"
	"runtime/debug"
	"time"
)

var EnvWatched = []string{"LANG", "LC_ALL", "LC_CTYPE", "SSH_AUTH_SOCK", "PATH"}

func Revision() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	return revisionOf(info)
}

func FileRevision(path string) string {
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return ""
	}
	return revisionOf(info)
}

func revisionOf(info *debug.BuildInfo) string {
	revision, modified := "", false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			revision = s.Value
		case "vcs.modified":
			modified = s.Value == "true"
		}
	}
	if revision == "" {
		if v := info.Main.Version; v != "" && v != "(devel)" {
			return v
		}
		return ""
	}
	if modified {
		revision += "+dirty"
	}
	return revision
}

func Executable() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		return resolved
	}
	return exe
}

func ModTime(path string) time.Time {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

func Env(getenv func(string) string) map[string]string {
	env := map[string]string{}
	for _, name := range EnvWatched {
		if v := getenv(name); v != "" {
			env[name] = v
		}
	}
	return env
}
