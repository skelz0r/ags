package diff

import (
	"regexp"
	"strings"
)

var (
	spaces     = regexp.MustCompile(`\p{Zs}`)
	lineBreaks = regexp.MustCompile(`\s*[\n\v\f\r\x{85}\x{2028}\x{2029}][\s\x{85}\x{2028}\x{2029}]*`)
)

func VisibleText(text string) string {
	return Visible(spaces.ReplaceAllString(strings.ReplaceAll(text, "\r\n", "\n"), " "))
}

func VisibleLine(text string) string {
	return Visible(Fold(text))
}

func Fold(text string) string {
	text = lineBreaks.ReplaceAllString(strings.TrimSpace(text), " ")
	return spaces.ReplaceAllString(strings.ReplaceAll(text, "\t", " "), " ")
}

func Indent(text, margin string) string {
	return strings.ReplaceAll(text, "\n", "\n"+margin)
}
