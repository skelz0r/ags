package config

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	gitTimeout           = 10 * time.Second
	gitFatal             = 128
	staleIndexLock       = 10 * time.Minute
	trackedLocalFile     = "tracked by git as %[1]q, so a pull could make it run without your approval: git rm --cached %[1]q from %[2]s, add it to .gitignore, then ags approve shows it and puts it back in service, or ags add when the project is not registered"
	trackedDirectoryLink = "the project directory goes through %[1]q, a link git tracks in %[2]s, so a pull could lead it to another local file: register the project by its real path"
)

var repositoryVariables = []string{
	"GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_PREFIX", "GIT_NAMESPACE",
	"GIT_OBJECT_DIRECTORY", "GIT_CEILING_DIRECTORIES", "GIT_OPTIONAL_LOCKS", "LC_ALL",
}

var noRepositoryProgram = []string{"-c", "core.fsmonitor=false", "-c", "safe.bareRepository=explicit", "-c", "advice.sparseIndexExpanded=false"}

type gitRepo struct {
	root  string
	index string
}

func findRepo(dir string) (gitRepo, bool) {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return gitRepo{}, false
	}
	for at := real; ; at = filepath.Dir(at) {
		dotGit := filepath.Join(at, ".git")
		if info, err := os.Stat(dotGit); err == nil {
			if info.IsDir() {
				return gitRepo{at, filepath.Join(dotGit, "index")}, true
			}
			if data, err := readRegular(dotGit, fileLimit); err == nil {
				if gitDir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir: "); ok {
					if !filepath.IsAbs(gitDir) {
						gitDir = filepath.Join(at, gitDir)
					}
					return gitRepo{at, filepath.Join(gitDir, "index")}, true
				}
			}
		}
		if at == filepath.Dir(at) {
			return gitRepo{}, false
		}
	}
}

func (r gitRepo) writing(path string) (since time.Time, writing bool) {
	lock, err := os.Stat(r.index + ".lock")
	if err != nil {
		return time.Time{}, false
	}
	file, err := os.Lstat(path)
	if err != nil {
		return time.Time{}, false
	}
	index, err := os.Stat(r.index)
	if err == nil && file.ModTime().Before(index.ModTime()) {
		return time.Time{}, false
	}
	return lock.ModTime(), true
}

func (r gitRepo) trackedName(path string) (string, error) {
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(r.root, filepath.Join(dir, filepath.Base(path)))
	if err != nil {
		return "", err
	}
	out, err := git(r.root, "ls-files", "-z")
	if err != nil {
		return "", err
	}
	local, localErr := os.Lstat(path)
	for _, listed := range strings.Split(out, "\x00") {
		if listed == filepath.ToSlash(rel) {
			return listed, nil
		}
		if localErr != nil || !couldName(listed, filepath.Base(path)) {
			continue
		}
		if other, err := os.Lstat(filepath.Join(r.root, filepath.FromSlash(listed))); err == nil && os.SameFile(local, other) {
			return listed, nil
		}
	}
	return "", nil
}

func couldName(listed, name string) bool {
	base := path.Base(listed)
	return strings.EqualFold(base, name) || strings.ContainsFunc(base, func(r rune) bool { return r > unicode.MaxASCII })
}

func git(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", slices.Concat(noRepositoryProgram, []string{"-C", dir}, args)...)
	cmd.WaitDelay = time.Second
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); !slices.Contains(repositoryVariables, name) {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "LC_ALL=C", "GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=")
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", fmt.Errorf("git did not answer within %s", gitTimeout)
	}
	return string(out), err
}

var trackedNames sync.Map

func LocalFileSignature(dir string) string {
	signature := pathSignature(filepath.Join(dir, LocalFileName))
	if signature == "" {
		return ""
	}
	for _, link := range linksTo(dir) {
		signature += "|" + pathSignature(link)
	}
	return signature
}

func pathSignature(path string) string {
	local, err := os.Lstat(path)
	if err != nil {
		return ""
	}
	repo, found := findRepo(filepath.Dir(path))
	if !found {
		return "no repository"
	}
	return repo.signature(local)
}

func (r gitRepo) signature(local fs.FileInfo) string {
	index := "-"
	if info, err := os.Stat(r.index); err == nil {
		index = fmt.Sprintf("%d:%d", info.ModTime().UnixNano(), info.Size())
	}
	return fmt.Sprintf("%s:%s:%d:%d", r.index, index, local.ModTime().UnixNano(), local.Size())
}

type trackedAnswer struct {
	signature string
	name      string
}

func (l Loader) checkUntracked(p *Project) Issues {
	repo, name, issues := trackedAs(p.LocalFile)
	if name != "" {
		issues.add(p.LocalFile, 0, trackedLocalFile, name, repo.root)
		issues[0].trackedSum = l.LocalSum(p.LocalFile)
	}
	for _, link := range linksTo(p.Dir) {
		if len(issues) > 0 {
			return issues
		}
		if repo, name, issues = trackedAs(link); name != "" {
			issues.add(p.LocalFile, 0, trackedDirectoryLink, link, repo.root)
			issues[0].trackedSum = l.LocalSum(p.LocalFile)
		}
	}
	return issues
}

func trackedAs(path string) (gitRepo, string, Issues) {
	var issues Issues
	repo, found := findRepo(filepath.Dir(path))
	if !found {
		return repo, "", nil
	}
	if since, writing := repo.writing(path); writing {
		issues.add(path, 0, "git is writing in this repository, whether it tracks this file is unknown: retry once git is done, or remove %s.lock if no git command runs", repo.index)
		issues[0].transient = time.Since(since) < staleIndexLock
		return repo, "", issues
	}
	signature := pathSignature(path)
	known, _ := trackedNames.Load(path)
	answer, _ := known.(trackedAnswer)
	if signature == "" || answer.signature != signature {
		name, err := repo.trackedName(path)
		if err != nil && !gitUnavailable(err) {
			issues.add(path, 0, "cannot tell whether git tracks it: %s", gitMessage(err))
			return repo, "", issues
		}
		answer = trackedAnswer{signature, name}
		if err == nil {
			trackedNames.Store(path, answer)
		}
	}
	return repo, answer.name, nil
}

func linksTo(dir string) []string {
	var links []string
	seen := map[string]bool{}
	for pending := []string{dir}; len(pending) > 0; pending = pending[1:] {
		for at := filepath.Clean(pending[0]); !seen[at]; at = filepath.Dir(at) {
			seen[at] = true
			target, err := os.Readlink(at)
			if err != nil {
				continue
			}
			links = append(links, at)
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(at), target)
			}
			pending = append(pending, target)
		}
	}
	return links
}

func (l Loader) checkUnchanged(p *Project, before string) Issues {
	var issues Issues
	if _, edited := l.Overrides[p.LocalFile]; edited || LocalFileSignature(p.Dir) == before {
		return nil
	}
	issues.add(p.LocalFile, 0, "this file or the git index changed while ags was reading it: retry")
	issues[0].transient = true
	return issues
}

func gitUnavailable(err error) bool {
	if errors.Is(err, exec.ErrNotFound) {
		return true
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return false
	}
	return exit.ExitCode() > 0 && exit.ExitCode() != gitFatal
}

func outsideRepository(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && strings.Contains(string(exit.Stderr), "not a git repository")
}

func gitMessage(err error) string {
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(exit.Stderr) > 0 {
		line, _, _ := strings.Cut(strings.TrimSpace(string(exit.Stderr)), "\n")
		return line
	}
	return err.Error()
}

func (p *Project) checkIgnored() {
	_, err := git(p.Dir, "check-ignore", "-q", LocalFileName)
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		p.Warnings.add(p.LocalFile, 0, "not ignored by git: add %s to .gitignore", LocalFileName)
	case !gitUnavailable(err) && !outsideRepository(err):
		p.Warnings.add(p.LocalFile, 0, "cannot tell whether git ignores it: %s", gitMessage(err))
	}
}
