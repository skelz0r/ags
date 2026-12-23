package diff

import (
	"fmt"
	"strings"
)

type line struct {
	prefix string
	text   string
}

func ApprovalLines(before, after string) string {
	lines, _ := compareApprovals(before, after)
	var out strings.Builder
	for _, l := range lines {
		out.WriteString(l.prefix + Visible(l.text) + "\n")
	}
	return out.String()
}

func ApprovalHunks(before, after string, context int) string {
	lines, sections := compareApprovals(before, after)
	return hunks(lines, sections, context)
}

func Hunks(before, after string, context int) string {
	lines := compare(split(before), split(after))
	return hunks(lines, make([]string, len(lines)), context)
}

func hunks(lines []line, sections []string, context int) string {
	keep := make([]bool, len(lines))
	for i, l := range lines {
		if l.prefix == unchanged {
			continue
		}
		for k := max(0, i-context); k <= min(len(lines)-1, i+context); k++ {
			keep[k] = true
		}
	}
	var out strings.Builder
	oldLine, newLine := 1, 1
	for i := 0; i < len(lines); {
		if !keep[i] {
			oldLine, newLine = advance(lines[i], oldLine, newLine)
			i++
			continue
		}
		end := i
		for end < len(lines) && keep[end] {
			end++
		}
		oldCount, newCount := 0, 0
		for _, l := range lines[i:end] {
			oldCount, newCount = advance(l, oldCount, newCount)
		}
		head := fmt.Sprintf("@@ -%d,%d +%d,%d @@ %s", oldLine, oldCount, newLine, newCount, Visible(sections[i]))
		out.WriteString(strings.TrimRight(head, " ") + "\n")
		for _, l := range lines[i:end] {
			out.WriteString(l.prefix + Visible(l.text) + "\n")
			oldLine, newLine = advance(l, oldLine, newLine)
		}
		i = end
	}
	return out.String()
}

const (
	unchanged = "  "
	added     = "+ "
	removed   = "- "
)

func advance(l line, oldLine, newLine int) (int, int) {
	switch l.prefix {
	case added:
		return oldLine, newLine + 1
	case removed:
		return oldLine + 1, newLine
	}
	return oldLine + 1, newLine + 1
}

const maxCompared = 4_000_000

func compare(a, b []string) []line {
	start := 0
	for start < min(len(a), len(b)) && a[start] == b[start] {
		start++
	}
	end := 0
	for end < min(len(a), len(b))-start && a[len(a)-1-end] == b[len(b)-1-end] {
		end++
	}
	out := prefixed(nil, unchanged, a[:start])
	out = append(out, changes(a[start:len(a)-end], b[start:len(b)-end])...)
	return prefixed(out, unchanged, a[len(a)-end:])
}

func prefixed(out []line, prefix string, texts []string) []line {
	for _, text := range texts {
		out = append(out, line{prefix, text})
	}
	return out
}

func changes(a, b []string) []line {
	if len(a)*len(b) > maxCompared {
		return prefixed(prefixed(nil, removed, a), added, b)
	}
	lcs := make([][]int32, len(a)+1)
	for i := range lcs {
		lcs[i] = make([]int32, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var out []line
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			out = append(out, line{unchanged, a[i]})
			i++
			j++
		case j < len(b) && (i == len(a) || lcs[i][j+1] > lcs[i+1][j]):
			out = append(out, line{added, b[j]})
			j++
		default:
			out = append(out, line{removed, a[i]})
			i++
		}
	}
	return out
}

func split(s string) []string {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func Style(lines string, added, removed func(string) string) []string {
	var out []string
	for _, l := range strings.Split(strings.TrimRight(lines, "\n"), "\n") {
		switch {
		case strings.HasPrefix(l, "+ "):
			l = added(l)
		case strings.HasPrefix(l, "- "):
			l = removed(l)
		}
		out = append(out, l)
	}
	return out
}
