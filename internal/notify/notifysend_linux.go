package notify

import (
	"os/exec"
	"strings"
)

var literalBody = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `\`, `\\`)

func send(title, message string) {
	program, err := exec.LookPath("notify-send")
	if err != nil {
		return
	}
	run(program, "--app-name=ags", "--", title, literalBody.Replace(message))
}
