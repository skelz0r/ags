package diff

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rivo/uniseg"
)

const (
	emojiSelector    = '\uFE0F'
	continuationMark = '↪'
	continuation     = string(continuationMark) + " "
	tabAsSpaces      = "    "
)

const MinWrapWidth = 8

const symbolsWithAnEmojiForm = "" +
	"©®‼⁉™ℹ↔↕↖↗↘↙↩⌨⏏⏭⏮⏯⏱⏲⏸⏹⏺Ⓜ▪▫▶◀◻◼☀☁☂☃☄☎☑☘☝☠☢☣☦☪☮☯☸☹☺♀♂" +
	"♟♠♣♥♦♨♻♾⚒⚔⚕⚖⚗⚙⚛⚜⚠⚧⚰⚱⛈⛏⛑⛓⛩⛰⛱⛴⛷⛸⛹✂✈✉✌✍✏✒✔✖✝✡✳✴❄❇❣❤➡⤴⤵⬅" +
	"⬆⬇〰〽㊗㊙🅰🅱🅾🅿🈂🈷🌡🌤🌥🌦🌧🌨🌩🌪🌫🌬🌶🍽🎖🎗🎙🎚🎛🎞🎟🏋🏌🏍🏎🏔🏕🏖🏗🏘🏙🏚🏛🏜🏝🏞🏟🏳🏵🏷🐿👁" +
	"📽🕉🕊🕯🕰🕳🕴🕵🕶🕷🕸🕹🖇🖊🖋🖌🖍🖐🖥🖨🖱🖲🖼🗂🗃🗄🗑🗒🗓🗜🗝🗞🗡🗣🗨🗯🗳🗺🛋🛍🛎🛏🛠🛡🛢🛣🛤🛥🛩🛰🛳"

var blankGraphics = map[rune]bool{
	'\u2800':     true,
	'\uFFFC':     true,
	'\U00013441': true,
	'\U00013442': true,
	'\U00016FE4': true,
	'\U0001D159': true,
}

func Visible(text string) string {
	var out strings.Builder
	var previous rune
	for len(text) > 0 {
		r, size := utf8.DecodeRuneInString(text)
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&out, "<0x%02X>", text[0])
		case strings.HasPrefix(text, "<U+"), strings.HasPrefix(text, "<0x"):
			out.WriteString("<U+003C>")
		case hidden(r) && !(r == emojiSelector && strings.ContainsRune(symbolsWithAnEmojiForm, previous)):
			fmt.Fprintf(&out, "<U+%04X>", r)
		default:
			out.WriteString(text[:size])
		}
		text = text[size:]
		previous = r
	}
	return out.String()
}

func hidden(r rune) bool {
	switch {
	case r == '\n', r == '\t':
		return false
	case !unicode.IsGraphic(r), blankGraphics[r], r == continuationMark:
		return true
	case unicode.Is(unicode.Zs, r):
		return r != ' '
	}
	return unicode.In(r, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point)
}

func Wrap(lines string, width int) string {
	if width <= 0 {
		return lines
	}
	width = max(width, MinWrapWidth)
	var out strings.Builder
	for _, l := range strings.Split(strings.TrimRight(lines, "\n"), "\n") {
		prefix := ""
		for _, p := range []string{unchanged, added, removed} {
			if strings.HasPrefix(l, p) {
				prefix = p
			}
		}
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
