package notify

import "strconv"

func send(title, message string) {
	script := "display notification " + strconv.Quote(message) + " with title " + strconv.Quote(title)
	run("osascript", "-e", script)
}
