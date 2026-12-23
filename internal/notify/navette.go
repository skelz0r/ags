package notify

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"github.com/skelz0r/ags/internal/locale"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	NavetteProgram = "navette"
	NavetteType    = "ags"
	navetteTimeout = 20 * time.Second

	descriptionMax = 100_000
	clippedNote    = "\n\n[…] Texte coupé, trop long pour l'inbox."
)

var paneVariables = []string{"CLAUDE_CODE_BRIDGE_SESSION_ID", "HERDR_PANE_ID"}

type NavetteItem struct {
	Key         string
	Dir         string
	Title       string
	Status      string
	Description string
	Target      string
	Options     []string
}

const (
	exitUsage         = 2
	exitNotExecutable = 126
	exitNotFound      = 127
)

var channelFailures = []string{
	"serveur navette indisponible",
	"server_url et device_token",
	"Token absent",
	"Ce client est trop ancien",
	"Trop d'essais",
}

var (
	requestFailure = regexp.MustCompile(`^POST /\S* : `)
	httpStatus     = regexp.MustCompile(`^POST /\S* : \d{3}$`)
)

type RefusedError struct {
	Reason string
}

func (e *RefusedError) Error() string { return "navette refused the item: " + e.Reason }

type Navette struct {
	Getenv func(string) string
}

func (n Navette) Program() (string, error) {
	for _, dir := range filepath.SplitList(n.Getenv("PATH")) {
		if dir == "" {
			continue
		}
		path := filepath.Join(dir, NavetteProgram)
		if info, err := os.Stat(path); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return path, nil
		}
	}
	return "", fmt.Errorf("%s not found in PATH", NavetteProgram)
}

func (n Navette) Post(ctx context.Context, item NavetteItem) error {
	program, err := n.Program()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, navetteTimeout)
	defer cancel()
	args := []string{"post",
		"--key", item.Key, "--type", NavetteType, "--title", withoutNUL(item.Title),
		"--status", item.Status, "--description", clipped(withoutNUL(item.Description))}
	if item.Target != "" && len(item.Options) > 0 {
		args = append(args, "--target", item.Target)
		for _, option := range item.Options {
			args = append(args, "--option", option)
		}
	} else if item.Status != "done" {
		args = append(args, "--no-options")
	}
	cmd := exec.CommandContext(ctx, program, args...)
	if info, err := os.Stat(item.Dir); err == nil && info.IsDir() {
		cmd.Dir = item.Dir
	}
	cmd.Env = n.env()
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("navette post timed out after %s", navetteTimeout)
	}
	if err == nil {
		return nil
	}
	if errors.Is(err, syscall.E2BIG) || errors.Is(err, syscall.EINVAL) {
		return &RefusedError{Reason: "the client cannot be started with this item: " + err.Error()}
	}
	reason := clientError(string(out))
	var exit *exec.ExitError
	if ctx.Err() == nil && errors.As(err, &exit) && refusal(exit.ExitCode(), reason) {
		return &RefusedError{Reason: cmp.Or(reason, err.Error())}
	}
	return fmt.Errorf("navette post: %v: %s", err, reason)
}

func withoutNUL(text string) string { return strings.ReplaceAll(text, "\x00", "") }

func clipped(text string) string {
	if len(text) <= descriptionMax {
		return text
	}
	end := descriptionMax - len(clippedNote)
	for !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + clippedNote
}

func refusal(exitCode int, reason string) bool {
	switch exitCode {
	case exitUsage:
		return true
	case -1, exitNotExecutable, exitNotFound:
		return false
	}
	for _, failure := range channelFailures {
		if strings.HasPrefix(reason, failure) {
			return false
		}
	}
	return !requestFailure.MatchString(reason) || httpStatus.MatchString(reason)
}

func clientError(output string) string {
	const prefix = "navette: "
	lines := strings.Split(output, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if reason, ok := strings.CutPrefix(lines[i], prefix); ok {
			return strings.TrimSpace(reason)
		}
	}
	return firstLine(output)
}

func (n Navette) env() []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if name == "PATH" || name == "HOME" || inherited(name) {
			continue
		}
		env = append(env, kv)
	}
	return append(locale.Ensure(env), "PATH="+n.Getenv("PATH"), "HOME="+n.Getenv("HOME"))
}

func inherited(name string) bool {
	for _, pane := range paneVariables {
		if name == pane {
			return true
		}
	}
	return false
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
