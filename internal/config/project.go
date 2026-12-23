package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/skelz0r/ags/internal/schedule"
	"gopkg.in/yaml.v3"
)

const PinnedFingerprint = 32

const (
	SharedFileName = ".ags.yml"
	LocalFileName  = ".ags.local.yml"
	OriginShared   = "shared"
	OriginLocal    = "local"
	DefaultCatchUp = 12 * time.Hour

	DefaultOutageTolerance = 30 * time.Minute

	maxJobs           = 100
	approvalTextLimit = 1024 * 1024
)

var jobName = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

var jobKeys = []string{"schedule", "prompt", "prompt_file", "command", "precheck", "precheck_timeout", "outage_tolerance", "catch_up", "enabled", "max_handoffs_per_day", approveFilesKey}

type field struct {
	Value string
	Line  int
	File  string
}

type rawJob struct {
	Name   string
	Line   int
	Fields map[string]field
	Files  []field
}

type rawFile struct {
	Path          string
	Exists        bool
	Parsed        bool
	Version       *field
	Timezone      *field
	Preprompt     *field
	PrepromptFile *field
	Jobs          []*rawJob
}

type Job struct {
	Project         string
	Name            string
	Origin          string
	File            string
	Line            int
	ScheduleExpr    string
	Schedule        *schedule.Schedule
	Prompt          string
	PromptFile      string
	CommandName     string
	DefaultCommand  bool
	Precheck        string
	PrecheckTimeout time.Duration
	OutageTolerance time.Duration
	CatchUp         time.Duration
	CatchUpNever    bool
	Enabled         bool
	MaxHandoffs     int
	LocalOverrides  []string
	Fingerprint     string
	ApprovalText    string
	ApprovedFiles   []ApprovedFile
	approval        approvalParts
}

func (j *Job) Key() string { return j.Project + "/" + j.Name }

func (j *Job) Shared() bool { return j.Origin == OriginShared }

func (j *Job) SharedPreprompt() string {
	if strings.TrimSpace(j.approval.preprompt) == "" {
		return ""
	}
	return "project preprompt:\n" + indentBlock(j.approval.preprompt)
}

func (j *Job) SharedPrepromptFingerprint() string {
	return fingerprint(j.SharedPreprompt())
}

func fingerprint(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

type Project struct {
	Name           string
	Dir            string
	Timezone       string
	Location       *time.Location
	Preprompt      string
	LocalPreprompt string
	Jobs           []*Job
	Warnings       Issues
	Sources        []string
	SharedFile     string
	LocalFile      string
	LocalReview    string
	LocalSum       string
}

func (p *Project) Job(name string) *Job {
	for _, j := range p.Jobs {
		if j.Name == name {
			return j
		}
	}
	return nil
}

type Loader struct {
	Machine         *Machine
	Overrides       map[string][]byte
	SkipIgnoreCheck bool
	snapshot        map[string]*snapshotFile
	toApprove       *int
	prompts         map[field]promptFile
}

type promptFile struct {
	text string
	path string
	err  error
}

func (l Loader) countToApprove(size int) error {
	if *l.toApprove += size; *l.toApprove > approvalTextLimit {
		return errTooMuchToApprove
	}
	return nil
}

type snapshotFile struct {
	data   []byte
	exists bool
	err    error
}

func (l Loader) read(path string) ([]byte, bool, error) {
	if data, ok := l.Overrides[path]; ok {
		return data, true, withinLimit(data, fileLimit)
	}
	if f, ok := l.snapshot[path]; ok {
		return f.data, f.exists, f.err
	}
	f := &snapshotFile{}
	f.data, f.err = readRegular(path, fileLimit)
	f.exists = f.err == nil
	if errors.Is(f.err, fs.ErrNotExist) {
		f.data, f.err = nil, nil
	}
	l.snapshot[path] = f
	return f.data, f.exists, f.err
}

func (l Loader) Load(name, dir string) (*Project, Issues) {
	l.snapshot, l.toApprove = map[string]*snapshotFile{}, new(int)
	l.prompts = map[field]promptFile{}
	p := &Project{
		Name:       name,
		Dir:        dir,
		SharedFile: filepath.Join(dir, SharedFileName),
		LocalFile:  filepath.Join(dir, LocalFileName),
		Sources:    []string{filepath.Join(dir, SharedFileName), filepath.Join(dir, LocalFileName)},
	}
	var issues Issues
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		issues.add(dir, 0, "project directory not found")
		return nil, issues
	}
	shared, sharedIssues := l.parseFile(p.SharedFile, true)
	before := LocalFileSignature(dir)
	local, localIssues := l.parseFile(p.LocalFile, false)
	issues.merge(sharedIssues)
	issues.merge(localIssues)
	present := local.Exists || isLink(p.LocalFile)
	if present {
		issues = append(issues, l.checkUntracked(p)...)
		issues = append(issues, l.checkUnchanged(p, before)...)
	}
	if len(issues) > 0 {
		return nil, issues
	}
	issues.merge(l.resolve(p, shared, local))
	if local.Exists && !l.SkipIgnoreCheck {
		p.checkIgnored()
	}
	if len(issues) > 0 {
		return nil, issues
	}
	if present {
		p.LocalReview, p.LocalSum = l.localReview(p, local), l.LocalSum(p.LocalFile)
	}
	return p, nil
}

func (p *Project) LocalReviewFingerprint() string {
	return fingerprint(p.LocalReview)
}

func isLink(path string) bool {
	_, err := os.Readlink(path)
	return err == nil
}

func (l Loader) LocalSum(file string) string {
	if target, err := os.Readlink(file); err == nil && l.Overrides[file] == nil {
		return fingerprint("link:" + target)
	}
	if l.snapshot == nil {
		l.snapshot = map[string]*snapshotFile{}
	}
	data, exists, err := l.read(file)
	if !exists && err == nil {
		return ""
	}
	return fingerprint(string(data))
}

func (l Loader) localReview(p *Project, local *rawFile) string {
	data, _, _ := l.read(p.LocalFile)
	text := strings.TrimSpace(string(data))
	if target, err := os.Readlink(p.LocalFile); err == nil {
		text = strings.TrimSpace(fmt.Sprintf("a link to %q: whatever changes that file, a pull included, changes what runs without asking you\n\n%s", target, text))
	}
	if text == "" {
		return ""
	}
	var files []field
	if local.PrepromptFile != nil {
		files = append(files, *local.PrepromptFile)
	}
	for _, job := range local.Jobs {
		if f, ok := job.Fields["prompt_file"]; ok {
			files = append(files, f)
		}
	}
	text += "\n"
	for _, f := range files {
		content, _, _ := l.readPromptFile(p, f)
		text += fmt.Sprintf("file %q:\n%s", f.Value, indentBlock(content))
	}
	return text
}

func (l Loader) parseFile(path string, shared bool) (*rawFile, Issues) {
	rf := &rawFile{Path: path}
	var issues Issues
	data, exists, err := l.read(path)
	if err != nil {
		rf.Exists = true
		issues.add(path, 0, "%v", err)
		return rf, issues
	}
	if !exists {
		rf.Parsed = true
		return rf, nil
	}
	rf.Exists = true
	root, parseIssues := parseDocument(path, data)
	if parseIssues != nil {
		return rf, parseIssues
	}
	rf.Parsed = true
	issues.merge(duplicateKeys(path, root))
	scalarField := func(p pair) *field {
		s, err := scalarString(p.value)
		if err != nil {
			issues.add(path, p.key.Line, "%s: %v", p.key.Value, err)
			return nil
		}
		return &field{Value: s, Line: p.key.Line, File: path}
	}
	for _, p := range pairsOf(root) {
		switch p.key.Value {
		case "version":
			rf.Version = scalarField(p)
		case "timezone":
			rf.Timezone = scalarField(p)
		case "preprompt":
			rf.Preprompt = scalarField(p)
		case "preprompt_file":
			rf.PrepromptFile = scalarField(p)
		case "jobs":
			issues.merge(rf.parseJobs(p.value))
		default:
			issues.add(path, p.key.Line, "unknown key %q", p.key.Value)
		}
	}
	switch {
	case rf.Version == nil && shared:
		issues.add(path, 1, "version is required (version: 1)")
	case rf.Version != nil && rf.Version.Value != "1":
		issues.add(path, rf.Version.Line, "unsupported version %q, expected 1", rf.Version.Value)
	}
	return rf, issues
}

func (rf *rawFile) parseJobs(node *yaml.Node) Issues {
	var issues Issues
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		return nil
	}
	if node.Kind != yaml.MappingNode {
		issues.add(rf.Path, node.Line, "jobs: expected a mapping")
		return issues
	}
	if count := len(node.Content) / 2; count > maxJobs {
		issues.add(rf.Path, node.Line, "jobs: %d jobs, at most %d in a file", count, maxJobs)
		return issues
	}
	for _, p := range pairsOf(node) {
		job := &rawJob{Name: p.key.Value, Line: p.key.Line, Fields: map[string]field{}}
		if !jobName.MatchString(job.Name) {
			issues.add(rf.Path, job.Line, "invalid job name %q: use [a-z0-9-], at most 40 characters", job.Name)
		}
		if p.value.Kind != yaml.MappingNode {
			issues.add(rf.Path, job.Line, "job %q: expected a mapping", job.Name)
			continue
		}
		for _, f := range pairsOf(p.value) {
			if !contains(jobKeys, f.key.Value) {
				issues.add(rf.Path, f.key.Line, "job %q: unknown key %q", job.Name, f.key.Value)
				continue
			}
			if f.key.Value == approveFilesKey {
				job.Files = rf.parseApproveFiles(job.Name, f, &issues)
				continue
			}
			if f.value.Kind != yaml.ScalarNode {
				issues.add(rf.Path, f.key.Line, "job %q: %s: expected a scalar", job.Name, f.key.Value)
				continue
			}
			value := f.value.Value
			if f.value.Tag == "!!null" {
				value = ""
			}
			if f.key.Value == "enabled" && f.value.Tag != "!!bool" {
				issues.add(rf.Path, f.key.Line, "job %q: enabled: expected true or false", job.Name)
				continue
			}
			if f.key.Value == "enabled" && job.paused() {
				continue
			}
			job.Fields[f.key.Value] = field{Value: value, Line: f.key.Line, File: rf.Path}
		}
		if _, ok := job.Fields["prompt"]; ok {
			if _, both := job.Fields["prompt_file"]; both {
				issues.add(rf.Path, job.Line, "job %q: prompt and prompt_file are exclusive", job.Name)
			}
		}
		rf.Jobs = append(rf.Jobs, job)
	}
	return issues
}

func (rf *rawFile) job(name string) *rawJob {
	for _, j := range rf.Jobs {
		if j.Name == name {
			return j
		}
	}
	return nil
}

func (l Loader) resolve(p *Project, shared, local *rawFile) Issues {
	var issues Issues
	p.Location = time.Local
	p.Timezone = time.Local.String()
	for _, tz := range []*field{shared.Timezone, local.Timezone} {
		if tz == nil || tz.Value == "" {
			continue
		}
		loc, err := time.LoadLocation(tz.Value)
		if err != nil {
			issues.add(tz.File, tz.Line, "unknown timezone %q", tz.Value)
			continue
		}
		p.Location, p.Timezone = loc, tz.Value
	}
	var err error
	if p.Preprompt, err = l.preprompt(p, shared); err != nil {
		issues.merge(err.(Issues))
	}
	if p.LocalPreprompt, err = l.preprompt(p, local); err != nil {
		issues.merge(err.(Issues))
	}
	for _, raw := range shared.Jobs {
		override := local.job(raw.Name)
		job, jobIssues := l.resolveJob(p, raw, override, shared.Path)
		issues.merge(jobIssues)
		if *l.toApprove > approvalTextLimit {
			return issues
		}
		if job != nil {
			p.Jobs = append(p.Jobs, job)
		}
	}
	for _, raw := range local.Jobs {
		if shared.job(raw.Name) != nil {
			continue
		}
		incomplete := false
		if _, ok := raw.Fields["schedule"]; !ok {
			incomplete = true
			issues.add(local.Path, raw.Line, "local job %q is incomplete: schedule is required for a job not in %s", raw.Name, SharedFileName)
		}
		_, hasPrompt := raw.Fields["prompt"]
		_, hasPromptFile := raw.Fields["prompt_file"]
		if !hasPrompt && !hasPromptFile {
			incomplete = true
			issues.add(local.Path, raw.Line, "local job %q is incomplete: prompt or prompt_file is required for a job not in %s", raw.Name, SharedFileName)
		}
		if incomplete {
			continue
		}
		job, jobIssues := l.resolveJob(p, raw, nil, local.Path)
		issues.merge(jobIssues)
		if job != nil {
			job.Origin = OriginLocal
			p.Jobs = append(p.Jobs, job)
		}
	}
	return issues
}

func (l Loader) preprompt(p *Project, rf *rawFile) (string, error) {
	var issues Issues
	if rf.Preprompt != nil && rf.PrepromptFile != nil {
		issues.add(rf.Path, rf.PrepromptFile.Line, "preprompt and preprompt_file are exclusive")
		return "", issues
	}
	if rf.Preprompt != nil {
		return rf.Preprompt.Value, nil
	}
	if rf.PrepromptFile == nil {
		return "", nil
	}
	text, path, err := l.readPromptFile(p, *rf.PrepromptFile)
	p.Sources = append(p.Sources, path)
	if err != nil {
		issues.add(rf.Path, rf.PrepromptFile.Line, "preprompt_file %q: %v", rf.PrepromptFile.Value, err)
		return "", issues
	}
	return text, nil
}

var errNotFound = errors.New("file not found")

var errTooMuchToApprove = fmt.Errorf("the jobs up to this one have over %d KiB to approve (prompts, preprompt repeated for each job, prechecks, %s), too long to review", approvalTextLimit/1024, approveFilesKey)

var errOutsideProject = errors.New("outside the project: a shared file only names files of its project, symbolic links resolved")

func (l Loader) readPromptFile(p *Project, f field) (string, string, error) {
	read, known := l.prompts[f]
	if !known {
		read.text, read.path, read.err = l.resolvePromptFile(p, f)
		l.prompts[f] = read
	}
	return read.text, read.path, read.err
}

func (l Loader) resolvePromptFile(p *Project, f field) (string, string, error) {
	path := f.Value
	if !filepath.IsAbs(path) {
		path = filepath.Join(p.Dir, path)
	}
	source := path
	if f.File == p.SharedFile {
		var err error
		if source, err = insideProject(p.Dir, path); err != nil {
			return "", path, err
		}
	}
	data, exists, err := l.read(source)
	if err != nil {
		return "", path, err
	}
	if !exists {
		return "", path, errNotFound
	}
	return string(data), path, nil
}

func insideProject(dir, path string) (string, error) {
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(path)
	switch {
	case errors.Is(err, fs.ErrNotExist) && (within(dir, path) || within(realDir, path)):
		return "", errNotFound
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return "", err
	case err != nil, !holds(realDir, real):
		return "", errOutsideProject
	}
	return real, nil
}

func holds(dir, path string) bool {
	root, err := os.Stat(dir)
	if err != nil {
		return false
	}
	for at := path; at != filepath.Dir(at); at = filepath.Dir(at) {
		if info, err := os.Stat(filepath.Dir(at)); err == nil && os.SameFile(root, info) {
			return true
		}
	}
	return false
}

func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}

func (l Loader) resolveJob(p *Project, shared, local *rawJob, file string) (*Job, Issues) {
	var issues Issues
	fields := map[string]field{}
	for k, v := range shared.Fields {
		fields[k] = v
	}
	job := &Job{
		Project: p.Name,
		Name:    shared.Name,
		Origin:  OriginShared,
		File:    file,
		Line:    shared.Line,
		Enabled: true,
		CatchUp: DefaultCatchUp,

		OutageTolerance: DefaultOutageTolerance,
	}
	if local != nil {
		for k := range local.Fields {
			if k == "prompt" || k == "prompt_file" {
				delete(fields, "prompt")
				delete(fields, "prompt_file")
			}
		}
		for k, v := range local.Fields {
			fields[k] = v
			job.LocalOverrides = append(job.LocalOverrides, k)
		}
		sort.Strings(job.LocalOverrides)
	}
	fieldFile := func(key string) string {
		if f, ok := fields[key]; ok {
			return f.File
		}
		return job.File
	}
	line := func(key string) int {
		if f, ok := fields[key]; ok {
			return f.Line
		}
		return job.Line
	}

	job.ScheduleExpr = fields["schedule"].Value
	if _, ok := fields["schedule"]; !ok {
		issues.add(job.File, job.Line, "job %q: schedule is required", job.Name)
	} else if sched, err := schedule.Parse(job.ScheduleExpr, p.Location); err != nil {
		issues.add(fieldFile("schedule"), line("schedule"), "job %q: %v", job.Name, err)
	} else {
		job.Schedule = sched
	}

	if f, ok := fields["prompt_file"]; ok {
		text, path, err := l.readPromptFile(p, f)
		p.Sources = append(p.Sources, path)
		job.PromptFile = f.Value
		if err != nil {
			issues.add(f.File, f.Line, "job %q: prompt_file %q: %v", job.Name, f.Value, err)
		}
		job.Prompt = text
	} else if f, ok := fields["prompt"]; ok {
		job.Prompt = f.Value
	} else {
		issues.add(job.File, job.Line, "job %q: prompt or prompt_file is required", job.Name)
	}
	if strings.TrimSpace(job.Prompt) == "" && len(issues) == 0 {
		issues.add(fieldFile("prompt"), line("prompt"), "job %q: the prompt is empty", job.Name)
	}

	job.CommandName = fields["command"].Value
	if job.CommandName == "" {
		job.CommandName, job.DefaultCommand = l.Machine.DefaultCommand, true
	}
	switch {
	case job.CommandName == "":
		issues.add(fieldFile("command"), line("command"), "job %q: no command and no default_command in %s", job.Name, l.Machine.Path)
	case l.Machine.Commands[job.CommandName] == nil:
		issues.add(fieldFile("command"), line("command"), unknownCommand, job.Name, job.CommandName, l.Machine.Path)
	}

	job.Precheck = fields["precheck"].Value
	if job.Precheck == "" && strings.Contains(job.Prompt, PrecheckOutputPlaceholder) {
		promptKey := "prompt"
		if job.PromptFile != "" {
			promptKey = "prompt_file"
		}
		p.Warnings.add(fieldFile(promptKey), line(promptKey), "job %q: the prompt uses %s but the job has no precheck: it is replaced by nothing", job.Name, PrecheckOutputPlaceholder)
	}

	if f, ok := fields["precheck_timeout"]; ok {
		if d, err := ParseDuration(f.Value); err != nil {
			issues.add(f.File, f.Line, "job %q: precheck_timeout: %v", job.Name, err)
		} else if d < time.Second {
			issues.add(f.File, f.Line, "job %q: precheck_timeout: at least 1s", job.Name)
		} else {
			job.PrecheckTimeout = d
		}
		if job.Precheck == "" {
			p.Warnings.add(f.File, f.Line, "job %q: precheck_timeout is set but the job has no precheck", job.Name)
		}
	}

	if f, ok := fields["outage_tolerance"]; ok {
		if d, err := ParseDuration(f.Value); err != nil {
			issues.add(f.File, f.Line, "job %q: outage_tolerance: %v", job.Name, err)
		} else {
			job.OutageTolerance = d
		}
		if job.Precheck == "" {
			p.Warnings.add(f.File, f.Line, "job %q: outage_tolerance is set but the job has no precheck", job.Name)
		}
	}

	if f, ok := fields["catch_up"]; ok {
		if f.Value == "never" {
			job.CatchUpNever = true
		} else if d, err := ParseDuration(f.Value); err != nil {
			issues.add(f.File, f.Line, "job %q: catch_up: %v", job.Name, err)
		} else {
			job.CatchUp = d
		}
	}
	if f, ok := fields["enabled"]; ok {
		job.Enabled = f.Value == "true"
	}
	if f, ok := fields["max_handoffs_per_day"]; ok {
		if n, err := strconv.Atoi(f.Value); err != nil || n < 1 {
			issues.add(f.File, f.Line, "job %q: max_handoffs_per_day: expected a positive integer", job.Name)
		} else {
			job.MaxHandoffs = n
		}
	}
	if len(issues) > 0 {
		return nil, issues
	}
	files, contents, fileIssues := l.approvedFiles(p, shared)
	if len(fileIssues) > 0 {
		return nil, fileIssues
	}
	job.ApprovedFiles = files
	approval, err := l.approvalParts(p, shared)
	if err != nil {
		f := shared.Fields["prompt_file"]
		issues.add(f.File, f.Line, "job %q: prompt_file %q: %v", job.Name, f.Value, err)
		return nil, issues
	}
	if file == p.SharedFile {
		if err := l.countToApprove(len(approval.String())); err != nil {
			issues.add(job.File, job.Line, "job %q: %v", job.Name, err)
			return nil, issues
		}
	}
	approval.files = contents
	job.approval = approval
	job.ApprovalText = approval.String()
	job.Fingerprint = fingerprint(job.ApprovalText)
	return job, nil
}

type approvalParts struct {
	command   string
	precheck  string
	preprompt string
	prompt    string
	files     string
}

func (l Loader) approvalParts(p *Project, shared *rawJob) (approvalParts, error) {
	parts := approvalParts{
		command:   shared.Fields["command"].Value,
		precheck:  shared.Fields["precheck"].Value,
		preprompt: p.Preprompt,
		prompt:    shared.Fields["prompt"].Value,
	}
	if f, ok := shared.Fields["prompt_file"]; ok {
		text, path, err := l.readPromptFile(p, f)
		if err != nil && !errors.Is(err, errNotFound) {
			return parts, err
		}
		p.Sources = append(p.Sources, path)
		parts.prompt = text
	}
	return parts, nil
}

func (a approvalParts) String() string {
	command := a.command
	if command == "" {
		command = "(default)"
	}
	var b strings.Builder
	b.WriteString(section("command", command))
	b.WriteString(section("precheck", a.precheck))
	b.WriteString("project preprompt:\n")
	b.WriteString(indentBlock(a.preprompt))
	b.WriteString("prompt:\n")
	b.WriteString(indentBlock(a.prompt))
	b.WriteString(a.files)
	return b.String()
}

func (j *Job) DiffersOnlyByPrecheck(reviewed *Job) bool {
	expected := reviewed.approval
	expected.precheck = j.approval.precheck
	return j.approval == expected
}

func section(name, value string) string {
	if strings.Contains(strings.TrimSuffix(value, "\n"), "\n") {
		return name + ":\n  " + strings.ReplaceAll(value, "\n", "\n  ") + "\n"
	}
	return name + ": " + value + "\n"
}

func (j *Job) ApprovedFieldsReplaced() []string {
	var names []string
	for _, name := range j.LocalOverrides {
		switch name {
		case "command", "precheck", "prompt":
			names = append(names, name)
		case "prompt_file":
			names = append(names, "prompt")
		}
	}
	return names
}

func (j *Job) LocalText() string {
	var b strings.Builder
	for _, name := range j.ApprovedFieldsReplaced() {
		switch name {
		case "command":
			b.WriteString(section(name, j.CommandName))
		case "precheck":
			b.WriteString(section(name, j.Precheck))
		case "prompt":
			b.WriteString("prompt:\n" + indentBlock(j.Prompt))
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return LocalFileName + " replaces this on your machine, without approval:\n" + indentBlock(b.String())
}

func indentBlock(text string) string {
	text = strings.TrimRight(text, "\n")
	if text == "" {
		return ""
	}
	return "  " + strings.ReplaceAll(text, "\n", "\n  ") + "\n"
}

func contains(list []string, s string) bool {
	for _, item := range list {
		if item == s {
			return true
		}
	}
	return false
}

func (j *Job) EffectivePrecheckTimeout(m *Machine) time.Duration {
	if j.PrecheckTimeout > 0 {
		return j.PrecheckTimeout
	}
	return m.PrecheckTimeout
}
