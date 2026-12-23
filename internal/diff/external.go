package diff

import (
	"regexp"
	"strings"
)

var spaces = regexp.MustCompile(`\p{Zs}`)

func VisibleText(text string) string {
	return Visible(spaces.ReplaceAllString(strings.ReplaceAll(text, "\r\n", "\n"), " "))
}

func VisibleLine(text string) string {
	return Visible(strings.Join(strings.Fields(text), " "))
}

func Indent(text, margin string) string {
	return strings.ReplaceAll(text, "\n", "\n"+margin)
}
