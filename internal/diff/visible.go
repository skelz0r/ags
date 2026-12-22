package diff

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rivo/uniseg"
)

const (
	firstTagSelector = 0xE0100
	minWrapWidth     = 8
	continuation     = "↪ "
	tabAsSpaces      = "    "
)

func Visible(text string) string {
	var out strings.Builder
	for len(text) > 0 {
		r, size := utf8.DecodeRuneInString(text)
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&out, "<0x%02X>", text[0])
		case hidden(r):
			fmt.Fprintf(&out, "<U+%04X>", r)
		default:
			out.WriteString(text[:size])
		}
		text = text[size:]
	}
	return out.String()
}

func hidden(r rune) bool {
	switch {
	case r == '\n', r == '\t':
		return false
	case !unicode.IsGraphic(r), r >= firstTagSelector && unicode.Is(unicode.Variation_Selector, r):
		return true
	}
	return unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r)
}

func Wrap(lines string, width int) string {
	if width <= 0 {
		return lines
	}
	width = max(width, minWrapWidth)
	var out strings.Builder
	for _, l := range strings.Split(strings.TrimRight(lines, "\n"), "\n") {
		prefix := l[:min(len(unchanged), len(l))]
		column := 0
		for graphemes := uniseg.NewGraphemes(strings.ReplaceAll(l, "\t", tabAsSpaces)); graphemes.Next(); {
			if column+graphemes.Width() > width {
				out.WriteString("\n" + prefix + continuation)
				column = uniseg.StringWidth(prefix + continuation)
			}
			out.WriteString(graphemes.Str())
			column += graphemes.Width()
		}
		out.WriteString("\n")
	}
	return out.String()
}
