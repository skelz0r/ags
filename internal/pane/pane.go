package pane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/skelz0r/ags/internal/state"
)

const (
	Herdr             = "herdr"
	Tmux              = "tmux"
	DispatchedSession = "NAVETTE_DISPATCHED"
	TmuxQuietFor      = 2 * time.Minute
	commandTimeout    = 10 * time.Second
)

type Outcome int

const (
	Closed Outcome = iota
	Gone
	Busy
)

var errNotFound = errors.New("pane not found")

type Muxes struct {
	Getenv func(string) string
}

func (m Muxes) Current(ctx context.Context) (state.DispatchedPane, bool, error) {
	if m.Getenv(DispatchedSession) == "" {
		return state.DispatchedPane{}, false, nil
	}
	switch {
	case m.Getenv("HERDR_ENV") == "1" && m.Getenv("HERDR_PANE_ID") != "":
		p := state.DispatchedPane{Mux: Herdr, ID: m.Getenv("HERDR_PANE_ID"), Socket: m.Getenv("HERDR_SOCKET_PATH")}
		program, err := m.program(Herdr, m.Getenv("HERDR_BIN_PATH"))
		if err != nil {
			return p, false, err
		}
		p.Program = program
		info, err := m.herdrPane(ctx, p)
		if err != nil {
			return p, false, err
		}
		p.Identity = info.TerminalID
		return p, p.Identity != "", nil
	case m.Getenv("TMUX") != "" && m.Getenv("TMUX_PANE") != "":
		socket, _, _ := strings.Cut(m.Getenv("TMUX"), ",")
		p := state.DispatchedPane{Mux: Tmux, ID: m.Getenv("TMUX_PANE"), Socket: socket}
		program, err := m.program(Tmux, "")
		if err != nil {
			return p, false, err
		}
		p.Program = program
		w, err := m.tmuxPane(ctx, p)
		if err != nil {
			return p, false, err
		}
		p.Identity = w.pid
		return p, p.Identity != "", nil
	}
	return state.DispatchedPane{}, false, nil
}

func (m Muxes) Close(ctx context.Context, p state.DispatchedPane, now time.Time) (Outcome, error) {
	switch p.Mux {
	case Herdr:
		return m.closeHerdr(ctx, p)
	case Tmux:
		return m.closeTmux(ctx, p, now)
	}
	return Gone, nil
}

func (m Muxes) program(name, given string) (string, error) {
	if filepath.IsAbs(given) && executable(given) {
		return given, nil
	}
	for _, dir := range filepath.SplitList(m.Getenv("PATH")) {
		if dir == "" {
			continue
		}
		if path := filepath.Join(dir, name); executable(path) {
			return path, nil
		}
	}
	return "", fmt.Errorf("%s not found in PATH", name)
}

func executable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
}

func (m Muxes) run(ctx context.Context, p state.DispatchedPane, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, p.Program, args...)
	cmd.Env = []string{"PATH=" + m.Getenv("PATH"), "HOME=" + m.Getenv("HOME")}
	if p.Mux == Herdr && p.Socket != "" {
		cmd.Env = append(cmd.Env, "HERDR_SOCKET_PATH="+p.Socket)
	}
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "", fmt.Errorf("%s %s timed out after %s", p.Mux, strings.Join(args[:min(2, len(args))], " "), commandTimeout)
	}
	if err != nil {
		return stdout.String(), fmt.Errorf("%s %s: %v: %s", p.Mux, strings.Join(args[:min(2, len(args))], " "), err, strings.TrimSpace(stdout.String()+stderr.String()))
	}
	return stdout.String(), nil
}

type herdrPane struct {
	TabID       string `json:"tab_id"`
	TerminalID  string `json:"terminal_id"`
	Agent       string `json:"agent"`
	AgentStatus string `json:"agent_status"`
}

func (m Muxes) herdrPane(ctx context.Context, p state.DispatchedPane) (herdrPane, error) {
	out, err := m.run(ctx, p, "pane", "get", p.ID)
	if err != nil {
		if strings.Contains(err.Error(), "pane_not_found") {
			return herdrPane{}, errNotFound
		}
		return herdrPane{}, err
	}
	var reply struct {
		Result struct {
			Pane herdrPane `json:"pane"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		return herdrPane{}, fmt.Errorf("herdr pane get %s: %v", p.ID, err)
	}
	return reply.Result.Pane, nil
}

func (h herdrPane) idle() bool {
	switch h.AgentStatus {
	case "idle", "done":
		return true
	case "unknown":
		return h.Agent == ""
	}
	return false
}

func (m Muxes) closeHerdr(ctx context.Context, p state.DispatchedPane) (Outcome, error) {
	info, err := m.herdrPane(ctx, p)
	if errors.Is(err, errNotFound) {
		return Gone, nil
	}
	if err != nil {
		return Busy, err
	}
	if info.TerminalID != p.Identity {
		return Gone, nil
	}
	if !info.idle() {
		return Busy, nil
	}
	out, err := m.run(ctx, p, "tab", "get", info.TabID)
	if err != nil {
		return Busy, err
	}
	var reply struct {
		Result struct {
			Tab struct {
				PaneCount int `json:"pane_count"`
			} `json:"tab"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		return Busy, fmt.Errorf("herdr tab get %s: %v", info.TabID, err)
	}
	if reply.Result.Tab.PaneCount == 1 {
		_, err = m.run(ctx, p, "tab", "close", info.TabID)
	} else {
		_, err = m.run(ctx, p, "pane", "close", p.ID)
	}
	if err != nil {
		return Busy, err
	}
	return Closed, nil
}

type tmuxPane struct {
	pid, window string
	panes       int
	activity    time.Time
}

const tmuxFormat = "#{pane_id}|#{pane_pid}|#{window_id}|#{window_panes}|#{window_activity}"

func ownSocket(path string) (bool, error) {
	if !filepath.IsAbs(path) {
		return false, nil
	}
	socket, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return false, err
	}
	closed := dir.Mode().Perm()&0o022 == 0 || dir.Mode()&fs.ModeSticky != 0
	return socket.Mode().Type() == fs.ModeSocket && ownedBy(socket, os.Getuid()) &&
		(ownedBy(dir, os.Getuid()) || ownedBy(dir, 0)) && closed, nil
}

func ownedBy(info fs.FileInfo, uid int) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == uid
}

func (m Muxes) tmuxPane(ctx context.Context, p state.DispatchedPane) (tmuxPane, error) {
	if own, err := ownSocket(p.Socket); err != nil {
		return tmuxPane{}, err
	} else if !own {
		return tmuxPane{}, errNotFound
	}
	out, err := m.run(ctx, p, "-S", p.Socket, "list-panes", "-a", "-F", tmuxFormat)
	if err != nil {
		if strings.Contains(err.Error(), "no server running") || strings.Contains(err.Error(), "error connecting") {
			return tmuxPane{}, errNotFound
		}
		return tmuxPane{}, err
	}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Split(line, "|")
		if len(fields) != 5 || fields[0] != p.ID {
			continue
		}
		panes, _ := strconv.Atoi(fields[3])
		activity, _ := strconv.ParseInt(fields[4], 10, 64)
		return tmuxPane{pid: fields[1], window: fields[2], panes: panes, activity: time.Unix(activity, 0)}, nil
	}
	return tmuxPane{}, errNotFound
}

func (m Muxes) closeTmux(ctx context.Context, p state.DispatchedPane, now time.Time) (Outcome, error) {
	w, err := m.tmuxPane(ctx, p)
	if errors.Is(err, errNotFound) {
		return Gone, nil
	}
	if err != nil {
		return Busy, err
	}
	if w.pid != p.Identity {
		return Gone, nil
	}
	if now.Sub(w.activity) < TmuxQuietFor {
		return Busy, nil
	}
	if w.panes == 1 {
		_, err = m.run(ctx, p, "-S", p.Socket, "kill-window", "-t", w.window)
	} else {
		_, err = m.run(ctx, p, "-S", p.Socket, "kill-pane", "-t", p.ID)
	}
	if err != nil {
		return Busy, err
	}
	return Closed, nil
}
