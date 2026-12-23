package notify

import (
	"slices"
	"strings"
	"testing"
)

func TestTheAlertTextIsNeverPartOfTheAppleScript(t *testing.T) {
	message := "-e \"quoted\" \u200b\\ text"
	args := sentWith(t, "osascript", "ags: proj/job failed", message)

	end := slices.Index(args, "--")
	if end < 0 || !slices.Equal(args[end+1:], []string{"ags: proj/job failed", "-e \"quoted\" <U+200B>\\ text"}) {
		t.Fatalf("expected the title and the message as arguments after --, got %q", args)
	}
	if script := strings.Join(args[:end], "\n"); strings.Contains(script, "quoted") {
		t.Fatalf("expected a constant script, got:\n%s", script)
	}
}
