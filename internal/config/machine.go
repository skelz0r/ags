package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	DefaultCommandTimeout  = 5 * time.Minute
	DefaultPrecheckTimeout = 60 * time.Second
	DefaultReportWithin    = 24 * time.Hour
	StdinPrompt            = "prompt"
	StdinNone              = "none"
)

type Command struct {
	Name         string
	Argv         []string
	Stdin        string
	PromptArg    bool
	Cwd          string
	Env          map[string]string
	Timeout      time.Duration
	ReportWithin time.Duration
	Line         int
}

func (c *Command) Reports() bool { return c.ReportWithin > 0 }

func (c *Command) LoadsProjectSettings() bool {
	argv := withoutEnv(c.Argv)
	if len(argv) == 0 || !strings.HasSuffix(filepath.Base(argv[0]), "claude") {
		return false
	}
	return !slices.ContainsFunc(argv[1:], func(arg string) bool {
		name, _, _ := strings.Cut(arg, "=")
		return name == "--setting-sources" || name == "--bare" || name == "--safe-mode"
	})
}

func withoutEnv(argv []string) []string {
	if len(argv) == 0 || filepath.Base(argv[0]) != "env" {
		return argv
	}
	rest := argv[1:]
	for len(rest) > 0 && (strings.HasPrefix(rest[0], "-") || strings.Contains(rest[0], "=")) {
		if rest[0] == "-u" && len(rest) > 1 {
			rest = rest[1:]
		}
		rest = rest[1:]
	}
	return rest
}

type Notifications struct {
	On       []string
	Channels []string
}

type Machine struct {
	Path            string
	Exists          bool
	DefaultCommand  string
	Preprompt       string
	PrecheckTimeout time.Duration
	Commands        map[string]*Command
	Notifications   Notifications
}

const (
	ChannelDesktop = "desktop"
	ChannelNavette = "navette"
	channelMacOS   = "macos"
)

func (m *Machine) Notifies(channel, event string) bool {
	if !m.HasChannel(channel) {
		return false
	}
	for _, on := range m.Notifications.On {
		if on == event {
			return true
		}
	}
	return false
}

func (m *Machine) HasChannel(channel string) bool {
	for _, ch := range m.Notifications.Channels {
		if ch == channel || channel == ChannelDesktop && ch == channelMacOS {
			return true
		}
	}
	return false
}

func (m *Machine) ReportWithin(command string) time.Duration {
	if cmd := m.Commands[command]; cmd != nil {
		return cmd.ReportWithin
	}
	return DefaultReportWithin
}

var defaultNotifications = Notifications{
	On:       []string{"failed", "missed", "precheck_error", "invalid", "unapproved", "no_report", "blocked", "health"},
	Channels: []string{ChannelDesktop},
}

func LoadMachine(path string) (*Machine, Issues) {
	m := &Machine{
		Path:            path,
		PrecheckTimeout: DefaultPrecheckTimeout,
		Commands:        map[string]*Command{},
		Notifications:   defaultNotifications,
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return m, nil
	}
	var issues Issues
	if err != nil {
		issues.add(path, 0, "%v", err)
		return m, issues
	}
	m.Exists = true
	root, parseIssues := parseDocument(path, data)
	if parseIssues != nil {
		return m, parseIssues
	}
	issues = append(issues, duplicateKeys(path, root)...)
	for _, p := range pairsOf(root) {
		line := p.key.Line
		switch p.key.Value {
		case "default_command":
			m.DefaultCommand, err = scalarString(p.value)
		case "preprompt":
			m.Preprompt, err = scalarString(p.value)
		case "precheck_timeout":
			var s string
			if s, err = scalarString(p.value); err == nil {
				m.PrecheckTimeout, err = ParseDuration(s)
			}
		case "commands":
			issues = append(issues, m.loadCommands(p.value)...)
		case "notifications":
			issues = append(issues, m.loadNotifications(p.value)...)
		default:
			issues.add(path, line, "unknown key %q", p.key.Value)
		}
		if err != nil {
			issues.add(path, line, "%s: %v", p.key.Value, err)
			err = nil
		}
	}
	if m.DefaultCommand != "" && m.Commands[m.DefaultCommand] == nil {
		issues.add(path, lookup(root, "default_command").Line, "default_command %q is not defined under commands", m.DefaultCommand)
	}
	return m, issues
}

func (m *Machine) loadCommands(node *yaml.Node) Issues {
	var issues Issues
	if node.Kind != yaml.MappingNode {
		issues.add(m.Path, node.Line, "commands: expected a mapping")
		return issues
	}
	for _, p := range pairsOf(node) {
		c := &Command{Name: p.key.Value, Stdin: StdinPrompt, Timeout: DefaultCommandTimeout, ReportWithin: DefaultReportWithin, Line: p.key.Line, Env: map[string]string{}}
		if p.value.Kind != yaml.MappingNode {
			issues.add(m.Path, p.key.Line, "command %q: expected a mapping", c.Name)
			continue
		}
		stdinSet := false
		var found Issues
		for _, f := range pairsOf(p.value) {
			var err error
			switch f.key.Value {
			case "argv":
				c.Argv, err = stringList(f.value)
			case "stdin":
				c.Stdin, err = scalarString(f.value)
				stdinSet = true
				if err == nil && c.Stdin != StdinPrompt && c.Stdin != StdinNone {
					err = errorf("expected prompt or none")
				}
			case "prompt_arg":
				c.PromptArg, err = scalarBool(f.value)
			case "cwd":
				c.Cwd, err = scalarString(f.value)
			case "env":
				c.Env, err = stringMap(f.value)
			case "timeout":
				var s string
				if s, err = scalarString(f.value); err == nil {
					c.Timeout, err = ParseDuration(s)
				}
			case "report_within":
				var s string
				if s, err = scalarString(f.value); err == nil && s == "never" {
					c.ReportWithin = 0
				} else if err == nil {
					if c.ReportWithin, err = ParseDuration(s); err == nil && c.ReportWithin == 0 {
						err = errorf("expected a positive duration, or never for a command that is not an agent")
					}
				}
			default:
				found.add(m.Path, f.key.Line, "command %q: unknown key %q", c.Name, f.key.Value)
			}
			if err != nil {
				found.add(m.Path, f.key.Line, "command %q: %s: %v", c.Name, f.key.Value, err)
			}
		}
		if len(c.Argv) == 0 {
			found.add(m.Path, c.Line, "command %q: argv is required", c.Name)
		}
		if c.PromptArg {
			if !stdinSet {
				c.Stdin = StdinNone
			}
			if !strings.Contains(strings.Join(c.Argv, "\x00"), "{prompt}") {
				found.add(m.Path, c.Line, "command %q: prompt_arg needs {prompt} in argv", c.Name)
			}
		}
		issues.merge(found)
		if len(found) == 0 {
			m.Commands[c.Name] = c
		}
	}
	return issues
}

func (m *Machine) loadNotifications(node *yaml.Node) Issues {
	var issues Issues
	if node.Kind != yaml.MappingNode {
		issues.add(m.Path, node.Line, "notifications: expected a mapping")
		return issues
	}
	for _, p := range pairsOf(node) {
		var err error
		switch p.key.Value {
		case "on":
			m.Notifications.On, err = stringList(p.value)
		case "channels":
			m.Notifications.Channels, err = stringList(p.value)
			for _, ch := range m.Notifications.Channels {
				if err == nil && ch != ChannelDesktop && ch != channelMacOS && ch != ChannelNavette {
					err = errorf("unknown channel %q, expected desktop or navette", ch)
				}
			}
		default:
			issues.add(m.Path, p.key.Line, "notifications: unknown key %q", p.key.Value)
		}
		if err != nil {
			issues.add(m.Path, p.key.Line, "notifications.%s: %v", p.key.Value, err)
		}
	}
	return issues
}
