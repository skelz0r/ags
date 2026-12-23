package pane_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/skelz0r/ags/internal/pane"
	"github.com/skelz0r/ags/internal/state"
)

func recordedTmuxPane(t *testing.T) (state.DispatchedPane, func() bool) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ags-pane")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	called := filepath.Join(dir, "called")
	program := filepath.Join(t.TempDir(), "tmux")
	script := "#!/bin/sh\ntouch '" + called + "'\necho '%1|42|@1|1|0'\n"
	if err := os.WriteFile(program, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	sockets := filepath.Join(dir, "sockets")
	if err := os.Mkdir(sockets, 0o700); err != nil {
		t.Fatal(err)
	}
	p := state.DispatchedPane{Mux: pane.Tmux, ID: "%1", Identity: "42", Program: program, Socket: filepath.Join(sockets, "default")}
	return p, func() bool {
		_, err := os.Stat(called)
		return err == nil
	}
}

func listen(t *testing.T, path string) {
	t.Helper()
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
}

func closePane(t *testing.T, p state.DispatchedPane) pane.Outcome {
	t.Helper()
	outcome, err := pane.Muxes{Getenv: os.Getenv}.Close(context.Background(), p, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return outcome
}

func TestAPaneBehindTheUsersOwnTmuxSocketIsClosed(t *testing.T) {
	p, called := recordedTmuxPane(t)
	listen(t, p.Socket)
	if outcome := closePane(t, p); outcome != pane.Closed || !called() {
		t.Fatalf("expected the pane closed through its socket, got outcome %v", outcome)
	}
}

func TestTmuxIsNeverSpokenToThroughASocketOthersCouldHavePutThere(t *testing.T) {
	for name, prepare := range map[string]func(p *state.DispatchedPane){
		"a directory anyone can write to": func(p *state.DispatchedPane) {
			listen(t, p.Socket)
			os.Chmod(filepath.Dir(p.Socket), 0o777)
		},
		"a file that is not a socket": func(p *state.DispatchedPane) {
			os.WriteFile(p.Socket, nil, 0o600)
		},
		"a link to a socket": func(p *state.DispatchedPane) {
			listen(t, p.Socket+".real")
			os.Symlink(p.Socket+".real", p.Socket)
		},
		"nothing left after a reboot": func(*state.DispatchedPane) {},
	} {
		t.Run(name, func(t *testing.T) {
			p, called := recordedTmuxPane(t)
			prepare(&p)
			if outcome := closePane(t, p); outcome != pane.Gone || called() {
				t.Fatalf("expected the pane given up without calling tmux, got outcome %v, called %v", outcome, called())
			}
		})
	}
}

func TestASocketThatCannotBeLookedAtIsTriedAgainLater(t *testing.T) {
	p, called := recordedTmuxPane(t)
	listen(t, p.Socket)
	sockets := filepath.Dir(p.Socket)
	os.Chmod(sockets, 0)
	t.Cleanup(func() { os.Chmod(sockets, 0o700) })
	if _, err := os.Lstat(p.Socket); err == nil {
		t.Skip("this account reads any directory")
	}
	outcome, err := pane.Muxes{Getenv: os.Getenv}.Close(context.Background(), p, time.Now())
	if outcome != pane.Busy || err == nil || called() {
		t.Fatalf("expected the pane kept for another try, got outcome %v, error %v", outcome, err)
	}
}
