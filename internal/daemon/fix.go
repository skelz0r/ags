package daemon

import (
	"fmt"
	"strings"
)

const silentSkipReason = "rien à faire"

func SilentSkipFix(precheck string) (string, bool) {
	lines := strings.Split(strings.TrimRight(precheck, "\n"), "\n")
	last := lastCommand(lines)
	changed := false
	for i, line := range lines {
		body := strings.TrimSpace(line)
		indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		switch {
		case body == "exit 1":
			lines[i] = fmt.Sprintf("%secho %s; exit 1", indent, shellQuote(fmt.Sprintf("%s (ligne %d du precheck)", silentSkipReason, i+1)))
			changed = true
		case strings.HasSuffix(body, "|| exit 1") && !strings.Contains(strings.TrimSuffix(body, "|| exit 1"), "exit"):
			lines[i] = strings.TrimSuffix(line, "exit 1") + fmt.Sprintf("{ echo %s; exit 1; }", shellQuote(fmt.Sprintf("%s (ligne %d du precheck)", silentSkipReason, i+1)))
			changed = true
		case i == last && bareTest(body):
			lines[i] = fmt.Sprintf("%s || { echo %s; exit 1; }", line, shellQuote(silentSkipReason+" : "+body+" est faux"))
			changed = true
		}
	}
	if !changed {
		return "", false
	}
	return strings.Join(lines, "\n") + "\n", true
}

func lastCommand(lines []string) int {
	for i := len(lines) - 1; i >= 0; i-- {
		if body := strings.TrimSpace(lines[i]); body != "" && !strings.HasPrefix(body, "#") {
			return i
		}
	}
	return -1
}

func bareTest(body string) bool {
	if strings.ContainsAny(body, ";&|`\\#") || strings.Contains(body, "$(") {
		return false
	}
	return strings.HasPrefix(body, "test ") || strings.HasPrefix(body, "[ ") && strings.HasSuffix(body, " ]")
}

func shellQuote(text string) string {
	return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
}
