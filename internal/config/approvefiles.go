package config

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	approveFilesKey  = "approve_files"
	maxApprovedFiles = 32
)

type ApprovedFile struct {
	Path string
	sum  [sha256.Size]byte
}

func (rf *rawFile) parseApproveFiles(job string, p pair, issues *Issues) []field {
	if filepath.Base(rf.Path) == LocalFileName {
		issues.add(rf.Path, p.key.Line, "job %q: %s only goes in %s: the local file needs no approval", job, approveFilesKey, SharedFileName)
		return nil
	}
	if p.value.Kind != yaml.SequenceNode {
		issues.add(rf.Path, p.key.Line, "job %q: %s: expected a list of files", job, approveFilesKey)
		return nil
	}
	if count := len(p.value.Content); count > maxApprovedFiles {
		issues.add(rf.Path, p.key.Line, "job %q: %s: %d files, at most %d for a job", job, approveFilesKey, count, maxApprovedFiles)
		return nil
	}
	var files []field
	for _, node := range p.value.Content {
		if node.Kind != yaml.ScalarNode || node.Value == "" || node.Tag == "!!null" {
			issues.add(rf.Path, node.Line, "job %q: %s: expected a path", job, approveFilesKey)
			continue
		}
		if slices.ContainsFunc(files, func(f field) bool { return filepath.Clean(f.Value) == filepath.Clean(node.Value) }) {
			issues.add(rf.Path, node.Line, "job %q: %s: %q is listed twice", job, approveFilesKey, node.Value)
			continue
		}
		files = append(files, field{Value: node.Value, Line: node.Line, File: rf.Path})
	}
	return files
}

func (l Loader) approvedFiles(p *Project, shared *rawJob) ([]ApprovedFile, string, Issues) {
	var issues Issues
	var files []ApprovedFile
	var text strings.Builder
	for _, f := range shared.Files {
		path := p.path(f.Value)
		p.Sources = append(p.Sources, path)
		content, err := readApprovedFile(p.Dir, path)
		if err == nil && slices.Contains(strings.Split(filepath.ToSlash(f.Value), "/"), "..") {
			err = errors.New("name it without ..: a shell may resolve it to another file")
		}
		if err != nil {
			issues.add(f.File, f.Line, "job %q: %s %q: %v", shared.Name, approveFilesKey, f.Value, err)
			continue
		}
		sum := sha256.Sum256(content)
		files = append(files, ApprovedFile{Path: f.Value, sum: sum})
		shown := fmt.Sprintf("file %q (sha256 %x):\n%s", f.Value, sum, indentBlock(string(content)))
		if err := l.countToApprove(len(shown)); err != nil {
			issues.add(f.File, f.Line, "job %q: %v", shared.Name, err)
			return nil, "", issues
		}
		text.WriteString(shown)
	}
	return files, text.String(), issues
}

func (p *Project) path(name string) string {
	if filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(p.Dir, name)
}

func readApprovedFile(dir, path string) ([]byte, error) {
	source, err := insideProject(dir, path)
	if err != nil {
		return nil, err
	}
	content, err := readRegular(source, fileLimit)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errNotFound
	}
	return content, err
}

func (p *Project) CopyApprovedFiles(j *Job, dir string) (string, bool, error) {
	type approvedCopy struct {
		target  string
		content []byte
		mode    fs.FileMode
	}
	copies := make([]approvedCopy, 0, len(j.ApprovedFiles))
	for _, f := range j.ApprovedFiles {
		path := p.path(f.Path)
		content, err := readApprovedFile(p.Dir, path)
		if err != nil || sha256.Sum256(content) != f.sum {
			return f.Path, true, nil
		}
		name, err := p.nameInProject(f.Path)
		if err != nil {
			return "", false, fmt.Errorf("%q: %w", f.Path, err)
		}
		mode := fs.FileMode(0o600)
		if info, err := os.Stat(path); err == nil && info.Mode()&0o111 != 0 {
			mode = 0o700
		}
		copies = append(copies, approvedCopy{filepath.Join(dir, name), content, mode})
	}
	for _, c := range copies {
		if err := os.MkdirAll(filepath.Dir(c.target), 0o700); err != nil {
			return "", false, err
		}
		if written, err := os.ReadFile(c.target); err == nil && !bytes.Equal(written, c.content) {
			return "", false, fmt.Errorf("%s: another declared file has this name on the disk of the runs", c.target)
		}
		if err := os.WriteFile(c.target, c.content, c.mode); err != nil {
			return "", false, err
		}
	}
	return "", false, nil
}

func (p *Project) nameInProject(name string) (string, error) {
	if !filepath.IsAbs(name) {
		return filepath.Clean(name), nil
	}
	root, err := os.Stat(p.Dir)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(name)
	if err != nil {
		return "", err
	}
	for _, path := range []string{name, real} {
		top := ""
		for at := filepath.Dir(path); at != filepath.Dir(at); at = filepath.Dir(at) {
			if info, err := os.Stat(at); err == nil && os.SameFile(root, info) {
				top = at
			}
		}
		if top != "" {
			return filepath.Rel(top, path)
		}
	}
	return "", errOutsideProject
}

func (p *Project) ChangedSinceLoaded(j *Job) (string, bool) {
	for _, f := range j.ApprovedFiles {
		content, err := readApprovedFile(p.Dir, p.path(f.Path))
		if err != nil || sha256.Sum256(content) != f.sum {
			return f.Path, true
		}
	}
	return "", false
}
