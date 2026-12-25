package tui

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/skelz0r/ags/internal/cli"
	"github.com/skelz0r/ags/internal/config"
	"github.com/skelz0r/ags/internal/diff"
	"github.com/skelz0r/ags/internal/paths"
	"github.com/skelz0r/ags/internal/state"
)

type screen int

const (
	screenAttention screen = iota
	screenProjects
	screenJobs
	screenRuns
	screenDetail
	screenApprove
	screenLocalFile
)

var (
	titleStyle    = lipgloss.NewStyle().Bold(true)
	selectedStyle = lipgloss.NewStyle().Reverse(true)
	dimStyle      = lipgloss.NewStyle().Faint(true)
	errorStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	okStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	warnStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
)

type prompt struct {
	fields  []string
	values  []string
	current string
	submit  func(values []string) tea.Cmd
}

type confirm struct {
	question string
	yes      func() tea.Cmd
}

type model struct {
	c      client
	width  int
	height int

	screen    screen
	attention cli.Attention
	projects  []project
	project   string
	jobs      []cli.JobView
	runs      []cli.RunView
	runsJob   string
	detail    []string
	rawDetail string
	approve   []pendingApproval
	reviewed  bool
	preprompt string
	localFile string
	adding    string
	localSum  string
	target    string
	cursor    map[screen]int
	scroll    int
	status    status
	message   string
	isError   bool
	prompt    *prompt
	confirm   *confirm
	previous  []screen
}

type refreshMsg struct{}
type tickMsg time.Time
type doneMsg struct {
	message string
	err     error
}

func Run(app *cli.App) error {
	m := &model{c: client{base: app, cache: state.NewRunCache()}, cursor: map[screen]int{}}
	m.reload()
	_, err := tea.NewProgram(m, tea.WithAltScreen()).Run()
	return err
}

func pathsOf(app *cli.App) paths.Paths { return paths.Resolve(app.Getenv) }

func (m *model) Init() tea.Cmd { return tick() }

func tick() tea.Cmd {
	return tea.Tick(5*time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m *model) reload() {
	m.status = m.c.daemonStatus()
	if at, err := m.c.attention(); err != nil {
		m.fail(err)
	} else {
		m.attention = at
	}
	projects, err := m.c.projects()
	if err != nil {
		m.fail(err)
	}
	m.projects = projects
	selected := ""
	if j := m.selectedJob(); j != nil {
		selected = j.Key
	}
	m.jobs = nil
	for _, p := range projects {
		if m.allJobs() || p.Name == m.project {
			m.jobs = append(m.jobs, p.Jobs...)
		}
	}
	for i, j := range m.jobs {
		if j.Key == selected {
			m.cursor[screenJobs] = i
		}
	}
	if m.screen == screenRuns {
		filters := []string{}
		if m.runsJob != "" {
			filters = append(filters, "--job", m.runsJob)
		}
		m.runs, _ = m.c.runs(filters...)
	}
	m.clamp()
}

func (m *model) allJobs() bool { return m.project == "" }

func (m *model) fail(err error) {
	m.message, m.isError = err.Error(), true
}

func (m *model) info(format string, args ...any) {
	m.message, m.isError = fmt.Sprintf(format, args...), false
}

func (m *model) rows() int {
	switch m.screen {
	case screenAttention:
		return len(m.attention.Items) + len(m.attention.Recent)
	case screenProjects:
		return len(m.projects)
	case screenJobs:
		return len(m.jobs)
	case screenRuns:
		return len(m.runs)
	}
	return 0
}

func (m *model) clamp() {
	n := m.rows()
	if m.cursor[m.screen] >= n {
		m.cursor[m.screen] = n - 1
	}
	if m.cursor[m.screen] < 0 {
		m.cursor[m.screen] = 0
	}
}

func (m *model) push(s screen) {
	m.previous = append(m.previous, m.screen)
	m.screen = s
	m.scroll = 0
}

func (m *model) back() {
	if len(m.previous) == 0 {
		return
	}
	m.screen = m.previous[len(m.previous)-1]
	m.previous = m.previous[:len(m.previous)-1]
	m.scroll = 0
	m.clamp()
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	cmd := m.handle(msg)
	if m.reviewing() {
		lines, _ := m.approvalLines()
		if m.screen == screenLocalFile {
			lines = m.localFileLines()
		}
		m.clampScroll(len(lines))
		if !m.fits() {
			m.scroll = 0
		}
		m.reviewed = m.reviewed || m.fits() && m.scroll+m.page() >= len(lines)
	}
	return m, cmd
}

func (m *model) handle(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		if m.reviewing() {
			m.message = ""
			if msg.Width != m.width {
				m.scroll = 0
			}
		}
		m.width, m.height = msg.Width, msg.Height
		m.wrapDetail()
		return nil
	case tickMsg:
		if m.prompt == nil && m.confirm == nil {
			m.reload()
		}
		return tick()
	case refreshMsg:
		m.reload()
		return nil
	case doneMsg:
		if msg.err != nil {
			m.fail(msg.err)
		} else if msg.message != "" {
			m.info("%s", msg.message)
		}
		m.reload()
		return nil
	case tea.KeyMsg:
		if msg.String() == "ctrl+c" {
			return tea.Quit
		}
		if m.prompt != nil {
			return m.updatePrompt(msg)
		}
		if m.confirm != nil {
			c := m.confirm
			m.confirm = nil
			if msg.String() == "y" {
				return c.yes()
			}
			m.info("cancelled")
			return nil
		}
		if m.reviewing() {
			m.message = ""
		}
		return m.updateKey(msg.String())
	}
	return nil
}

func (m *model) updatePrompt(msg tea.KeyMsg) tea.Cmd {
	p := m.prompt
	switch msg.Type {
	case tea.KeyEsc:
		m.prompt = nil
		m.info("cancelled")
	case tea.KeyEnter:
		p.values = append(p.values, strings.TrimSpace(p.current))
		p.current = ""
		if len(p.values) == len(p.fields) {
			m.prompt = nil
			return p.submit(p.values)
		}
	case tea.KeyBackspace:
		if r := []rune(p.current); len(r) > 0 {
			p.current = string(r[:len(r)-1])
		}
	case tea.KeySpace:
		p.current += " "
	case tea.KeyRunes:
		p.current += string(msg.Runes)
	}
	return nil
}

func (m *model) selectedProject() *project {
	i := m.cursor[screenProjects]
	if i < len(m.projects) {
		return &m.projects[i]
	}
	return nil
}

func (m *model) selectedJob() *cli.JobView {
	i := m.cursor[screenJobs]
	if i < len(m.jobs) {
		return &m.jobs[i]
	}
	return nil
}

func (m *model) run(message string, args ...string) tea.Cmd {
	return func() tea.Msg {
		_, err := m.c.call(nil, args...)
		return doneMsg{message: message, err: err}
	}
}

func (m *model) scrollable() bool {
	return m.screen == screenDetail || m.reviewing() || m.screen == screenLocalFile
}

func (m *model) updateKey(key string) tea.Cmd {
	switch key {
	case "q":
		if len(m.previous) == 0 {
			return tea.Quit
		}
		m.back()
		return nil
	case "esc", "backspace", "left", "h":
		m.back()
		return nil
	case "up", "k":
		if m.scrollable() {
			m.scroll = max(0, m.scroll-1)
		} else {
			m.cursor[m.screen]--
			m.clamp()
		}
		return nil
	case "down", "j":
		if m.scrollable() {
			m.scroll++
		} else {
			m.cursor[m.screen]++
			m.clamp()
		}
		return nil
	case "pgdown", " ":
		if m.screen == screenDetail || m.reviewing() {
			m.scroll += max(1, m.page()-1)
		}
		return nil
	case "pgup":
		if m.screen == screenDetail || m.reviewing() {
			m.scroll = max(0, m.scroll-max(1, m.page()-1))
		}
		return nil
	case "R":
		m.push(screenRuns)
		m.runsJob = ""
		m.reload()
		return nil
	}
	switch m.screen {
	case screenAttention:
		return m.attentionKey(key)
	case screenProjects:
		return m.projectsKey(key)
	case screenJobs:
		return m.jobsKey(key)
	case screenRuns:
		if key == "enter" && m.cursor[screenRuns] < len(m.runs) {
			m.openDetail(m.runs[m.cursor[screenRuns]].ID)
		}
	case screenLocalFile:
		if key == "y" {
			if m.unread() {
				return nil
			}
			m.back()
			return m.run("added "+m.adding, "add", m.adding, "--accept-local", "--local-fingerprint", m.localSum)
		}
	case screenApprove:
		if key == "y" {
			if m.unread() {
				return nil
			}
			target := m.target
			var reviewed []string
			for _, p := range m.approve {
				reviewed = append(reviewed, p.Fingerprint)
			}
			m.back()
			message := "approved"
			if strings.HasSuffix(m.approve[0].Job, "/"+config.LocalFileName) {
				message = "local file accepted, its jobs may still wait for approval"
			}
			return m.run(message, "approve", target, "--yes", "--fingerprints", strings.Join(reviewed, ","))
		}
	}
	return nil
}

func (m *model) projectsKey(key string) tea.Cmd {
	p := m.selectedProject()
	switch key {
	case "enter", "right", "l":
		if p != nil {
			m.openProject(p.Name)
		}
	case "J":
		m.openProject("")
	case "a":
		m.prompt = &prompt{fields: []string{"path of the project (~ allowed)"}, submit: func(v []string) tea.Cmd {
			return m.add(v[0])
		}}
	case "d":
		if p != nil {
			name := p.Name
			m.confirm = &confirm{question: "remove project " + name + " (history kept)?", yes: func() tea.Cmd {
				return m.run("removed "+name, "remove", name)
			}}
		}
	}
	return nil
}

func (m *model) jobsKey(key string) tea.Cmd {
	j := m.selectedJob()
	switch key {
	case "enter", "right", "l":
		if j != nil {
			m.runsJob = j.Key
			m.push(screenRuns)
			m.reload()
		}
	case "n":
		fields := []string{"shared or local (s/l)", "job name", "schedule (cron)", "prompt"}
		if m.allJobs() {
			fields = append([]string{"project"}, fields...)
		}
		project := m.project
		m.prompt = &prompt{fields: fields, submit: func(v []string) tea.Cmd {
			if project == "" {
				project, v = v[0], v[1:]
			}
			args := []string{"new", project + "/" + v[1], "--schedule", v[2], "--prompt", v[3]}
			if strings.HasPrefix(strings.ToLower(v[0]), "l") {
				args = append(args, "--local")
			}
			return func() tea.Msg {
				var job cli.JobView
				if _, err := m.c.call(&job, args...); err != nil {
					return doneMsg{err: err}
				}
				if !job.Approved {
					return doneMsg{message: "added " + v[1] + ", waits for approval: select it, then A"}
				}
				return doneMsg{message: "added " + v[1]}
			}
		}}
	case "e":
		if j != nil {
			return m.edit(j)
		}
	case "d":
		if j != nil {
			key := j.Key
			m.confirm = &confirm{question: fmt.Sprintf("delete %s from %s?", key, j.File), yes: func() tea.Cmd {
				return m.run("deleted "+key, "delete", key, "--yes")
			}}
		}
	case "p":
		if j != nil {
			if j.Enabled {
				return m.run("paused "+j.Key, "pause", j.Key)
			}
			return m.run("resumed "+j.Key, "resume", j.Key)
		}
	case "r":
		if j != nil {
			return m.runNow(j.Key)
		}
	case "A":
		if !m.allJobs() {
			return m.review(m.project)
		}
		if j != nil {
			return m.review(j.Key)
		}
	}
	return nil
}

func (m *model) add(path string) tea.Cmd {
	localFile, fingerprint, err := m.c.add(path)
	switch {
	case err != nil && localFile != "":
		m.localFile, m.localSum, m.adding, m.reviewed = localFile, fingerprint, path, false
		m.push(screenLocalFile)
	case err != nil:
		m.fail(err)
	default:
		m.info("added %s", path)
		m.reload()
	}
	return nil
}

func (m *model) review(target string) tea.Cmd {
	pending, preprompt, err := m.c.pending(target)
	if err != nil {
		m.fail(err)
		return nil
	}
	if len(pending) == 0 {
		m.info("nothing to approve%s", map[bool]string{true: ", .ags.local.yml adds a preprompt: ags approve shows it"}[preprompt != ""])
		return nil
	}
	m.approve, m.preprompt, m.target, m.reviewed = pending, preprompt, target, false
	m.push(screenApprove)
	return nil
}

func (m *model) edit(j *cli.JobView) tea.Cmd {
	editor := m.c.base.Getenv("EDITOR")
	if editor == "" {
		editor = "vi"
	}
	var target struct {
		File string `json:"file"`
		Line int    `json:"line"`
	}
	if _, err := m.c.call(&target, "edit", j.Key); err != nil {
		m.fail(err)
		return nil
	}
	parts := strings.Fields(editor)
	cmd := exec.Command(parts[0], append(parts[1:], fmt.Sprintf("+%d", target.Line), target.File)...)
	project := j.Project
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		if err != nil {
			return doneMsg{err: err}
		}
		for _, p := range m.projects {
			if p.Name == project {
				if _, err := m.c.call(nil, "validate", p.Path); err != nil {
					return doneMsg{err: err}
				}
			}
		}
		return doneMsg{message: "saved and valid"}
	})
}

func (m *model) runNow(key string) tea.Cmd {
	return func() tea.Msg {
		exe, err := m.c.base.Exe()
		if err != nil {
			return doneMsg{err: err}
		}
		devnull, _ := os.Open(os.DevNull)
		cmd := exec.Command(exe, "run", key)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = devnull, devnull, devnull
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return doneMsg{err: err}
		}
		go cmd.Wait()
		return doneMsg{message: "started " + key + " in the background, see its runs"}
	}
}

func (m *model) View() string {
	var b strings.Builder
	body := m.body()
	b.WriteString(body)
	b.WriteString("\n")
	b.WriteString(m.footer())
	return b.String()
}

func (m *model) body() string {
	switch m.screen {
	case screenJobs:
		return m.jobsView()
	case screenRuns:
		return m.runsView()
	case screenDetail:
		return m.scrolled(titleStyle.Render("Run")+"\n", m.detail)
	case screenApprove:
		lines, heads := m.approvalLines()
		return m.scrolled(titleStyle.Render("Approve "+m.target)+dimStyle.Render("  y approve all, esc cancel")+"\n", lines) + "\n" + m.below(len(lines), heads)
	case screenLocalFile:
		lines := m.localFileLines()
		return m.scrolled(titleStyle.Render("Add a project")+dimStyle.Render("  y add with this local file, esc cancel")+"\n", lines) + "\n" + m.below(len(lines), nil)
	case screenProjects:
		return m.projectsView()
	}
	return m.attentionView()
}

func (m *model) openDetail(run string) {
	text, err := m.c.detail(run)
	if err != nil {
		m.fail(err)
		return
	}
	m.rawDetail = text
	m.wrapDetail()
	m.push(screenDetail)
}

func (m *model) wrapDetail() {
	m.detail = strings.Split(diff.Wrap(m.rawDetail, m.width), "\n")
}

func (m *model) approvalLines() (lines []string, heads []int) {
	for _, p := range m.approve {
		head := "--- " + p.Job
		if p.First {
			head += " (never approved)"
		}
		heads = append(heads, len(lines))
		for _, l := range strings.Split(strings.TrimRight(diff.Wrap(head, m.width), "\n"), "\n") {
			lines = append(lines, titleStyle.Render(l))
		}
		if p.Note != "" {
			for _, l := range strings.Split(strings.TrimRight(diff.Wrap(p.Note, m.width), "\n"), "\n") {
				lines = append(lines, warnStyle.Render(l))
			}
		}
		lines = append(lines, diff.Style(diff.Wrap(p.Diff, m.width), render(okStyle), render(errorStyle))...)
		if p.LocalText != "" {
			for _, l := range strings.Split(strings.TrimRight(diff.Wrap(p.LocalText, m.width), "\n"), "\n") {
				lines = append(lines, warnStyle.Render(l))
			}
		}
	}
	if note := cli.LocalPrepromptNote(m.preprompt); note != "" {
		lines = append(lines, "")
		for _, l := range strings.Split(strings.TrimRight(diff.Wrap("  "+note, m.width), "\n"), "\n") {
			lines = append(lines, warnStyle.Render(l))
		}
	}
	return lines, heads
}

func (m *model) localFileLines() []string {
	lines := strings.Split(strings.TrimRight(diff.Wrap(indent(m.localFile), m.width), "\n"), "\n")
	return append([]string{warnStyle.Render("the .ags.local.yml of " + diff.VisibleLine(m.adding) + " runs without approval"), ""}, lines...)
}

func (m *model) reviewing() bool {
	return m.screen == screenApprove || m.screen == screenLocalFile
}

func (m *model) unread() bool {
	switch {
	case m.reviewed:
		return false
	case m.fits():
		m.fail(errors.New("not approved: scroll to the end first (space, down)"))
	default:
		m.fail(errors.New("not approved: enlarge the window"))
	}
	return true
}

func (m *model) below(lines int, heads []int) string {
	end := m.scroll + m.page()
	if end >= lines {
		return dimStyle.Render("end of the diff")
	}
	text := fmt.Sprintf("↓ %d more line(s)", lines-end)
	jobs := 0
	for _, head := range heads {
		if head >= end {
			jobs++
		}
	}
	if jobs > 0 {
		text += fmt.Sprintf(", %d more job(s)", jobs)
	}
	return warnStyle.Render(text + " below: space, down")
}

func (m *model) page() int { return max(1, m.height-4) }

func (m *model) fits() bool { return m.height > 4 && m.width >= diff.MinWrapWidth }

func (m *model) clampScroll(lines int) {
	m.scroll = min(m.scroll, max(0, lines-m.page()))
}

func (m *model) scrolled(header string, lines []string) string {
	m.clampScroll(len(lines))
	end := min(len(lines), m.scroll+m.page())
	return header + strings.Join(lines[m.scroll:end], "\n")
}

func (m *model) table(header string, rows []string, selected int) string {
	var b strings.Builder
	b.WriteString(dimStyle.Render(header) + "\n")
	visible := max(1, m.height-5)
	start := 0
	if selected >= visible {
		start = selected - visible + 1
	}
	for i := start; i < len(rows) && i < start+visible; i++ {
		row := rows[i]
		if i == selected {
			row = selectedStyle.Render(row)
		}
		b.WriteString(row + "\n")
	}
	return b.String()
}

func (m *model) projectsView() string {
	var rows []string
	for _, p := range m.projects {
		next, lastFailure := "-", "-"
		var soonest time.Time
		for _, j := range p.Jobs {
			if len(j.Next) > 0 && j.Enabled && (soonest.IsZero() || j.Next[0].Before(soonest)) {
				soonest = j.Next[0]
			}
			if j.LastRun != nil && (j.LastRun.Status == "failed" || j.LastRun.Status == "precheck_error") {
				lastFailure = j.Name + " " + j.LastRun.ScheduledFor.Local().Format("01-02 15:04")
			}
		}
		if !soonest.IsZero() {
			next = soonest.Local().Format("Mon 01-02 15:04")
		}
		jobs := fmt.Sprint(len(p.Jobs))
		if len(p.Errors) > 0 {
			jobs = "invalid"
		}
		rows = append(rows, fmt.Sprintf("%-24s %-8s %-16s %s", trunc(p.Name, 24), jobs, next, lastFailure))
	}
	header := fmt.Sprintf("%-24s %-8s %-16s %s", "PROJECT", "JOBS", "NEXT RUN", "LAST FAILURE")
	out := titleStyle.Render("Projects") + dimStyle.Render("  enter open, J all jobs, a add, d remove, R all runs, esc attention") + "\n" + m.table(header, rows, m.cursor[screenProjects])
	if p := m.selectedProject(); p != nil {
		for _, e := range p.Errors {
			out += errorStyle.Render(diff.VisibleLine(e.String())) + "\n"
		}
	}
	return out
}

func (m *model) jobsView() string {
	format := "%-22s %-26s %-10s %-7s %-16s %-30s %s"
	columns := func(j cli.JobView, cells ...any) string {
		line := fmt.Sprintf(format, cells...)
		if m.allJobs() {
			line = fmt.Sprintf("%-20s ", trunc(j.Project, 20)) + line
		}
		return line
	}
	var rows []string
	for _, j := range m.jobs {
		last := "-"
		if j.LastRun != nil {
			last = j.LastRun.LastScheduled().Local().Format("01-02 15:04") + " " + cli.StatusLabel(j.LastRun.Status, j.LastRun.Reason)
		}
		next := "-"
		if len(j.Next) > 0 {
			next = j.Next[0].Local().Format("Mon 01-02 15:04")
		}
		var flags []string
		if !j.Enabled {
			flags = append(flags, "paused")
		}
		if !j.Approved {
			flags = append(flags, "unapproved")
		}
		rows = append(rows, columns(j, trunc(j.Name, 22), trunc(j.Description, 26), trunc(j.Command, 10), j.Origin, next, trunc(last, 30), strings.Join(flags, ",")))
	}
	header := columns(cli.JobView{Project: "PROJECT"}, "JOB", "SCHEDULE", "COMMAND", "ORIGIN", "NEXT", "LAST RUN", "STATE")
	title, approve := "Jobs of "+m.project, "A approve"
	if m.allJobs() {
		title, approve = "All jobs", "A approve the job"
	}
	out := titleStyle.Render(title) + dimStyle.Render("  enter runs, n new, e edit, d delete, p pause/resume, r run now, "+approve+", esc back") + "\n" + m.table(header, rows, m.cursor[screenJobs])
	for _, p := range m.projects {
		if !m.allJobs() && p.Name != m.project {
			continue
		}
		prefix := ""
		if m.allJobs() {
			prefix = p.Name + ": "
		}
		for _, e := range p.Errors {
			out += errorStyle.Render(diff.VisibleLine(prefix+e.String())) + "\n"
		}
		for _, w := range p.Warnings {
			out += warnStyle.Render(diff.VisibleLine(prefix+w.String())) + "\n"
		}
	}
	return out
}

func (m *model) runsView() string {
	title := "All runs"
	if m.runsJob != "" {
		title = "Runs of " + m.runsJob
	}
	var rows []string
	for _, r := range m.runs {
		duration, exit := "-", "-"
		if r.EndedAt != nil && r.StartedAt != nil {
			duration = time.Duration(r.DurationSeconds * float64(time.Second)).Round(time.Second).String()
		}
		if r.ExitCode != nil {
			exit = fmt.Sprint(*r.ExitCode)
		}
		rows = append(rows, fmt.Sprintf("%-16s %-30s %-9s %-28s %-8s %-9s %s", r.LastScheduled().Local().Format("01-02 15:04:05"), trunc(r.Project+"/"+r.Job, 30), orDash(r.Trigger), trunc(r.Label(), 28), r.ReportLabel(), duration, exit))
	}
	header := fmt.Sprintf("%-16s %-30s %-9s %-28s %-8s %-9s %s", "TIME", "JOB", "TRIGGER", "STATUS", "REPORT", "DURATION", "EXIT")
	return titleStyle.Render(title) + dimStyle.Render("  enter details, esc back") + "\n" + m.table(header, rows, m.cursor[screenRuns])
}

func (m *model) footer() string {
	var parts []string
	if m.status.alive {
		parts = append(parts, okStyle.Render("daemon ok")+dimStyle.Render(" "+diff.VisibleLine(m.status.detail)))
	} else {
		parts = append(parts, errorStyle.Render("daemon down")+dimStyle.Render(" "+diff.VisibleLine(m.status.detail)))
	}
	errs := append([]string(nil), m.status.errors...)
	sort.Strings(errs)
	for _, e := range errs {
		parts = append(parts, errorStyle.Render(trunc(e, 80)))
	}
	line := strings.Join(parts, "  ")
	switch {
	case m.prompt != nil:
		line = titleStyle.Render(m.prompt.fields[len(m.prompt.values)]+": ") + diff.VisibleText(strings.ReplaceAll(m.prompt.current, "\n", " ")) + "█"
	case m.confirm != nil:
		line = warnStyle.Render(diff.VisibleLine(m.confirm.question) + " [y/N]")
	case m.message != "":
		style := okStyle
		if m.isError {
			style = errorStyle
		}
		line = style.Render(trunc(strings.ReplaceAll(m.message, "\n", " | "), max(20, m.width-2))) + "\n" + line
	}
	return line
}

func indent(text string) string {
	return "  " + strings.ReplaceAll(strings.TrimRight(text, "\n"), "\n", "\n  ")
}

func trunc(s string, n int) string {
	s = diff.VisibleLine(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func render(s lipgloss.Style) func(string) string {
	return func(text string) string { return s.Render(text) }
}
