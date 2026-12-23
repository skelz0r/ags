package diff

import (
	"slices"
	"strconv"
	"strings"
)

var jobSections = []string{"command", "precheck", "project preprompt", "prompt"}

const (
	otherLayout = "earlier layout"
	sectionEnd  = "\x00"
	fileSection = "file "
	fileSum     = " (sha256 "
)

func compareApprovals(before, after string) ([]line, []string) {
	numbers := map[string]string{}
	lines := compare(withSections(before, numbers), withSections(after, numbers))
	names := map[string]string{}
	for name, number := range numbers {
		names[number] = name
	}
	sections := make([]string, len(lines))
	for i, l := range lines {
		number, text, _ := strings.Cut(l.text, sectionEnd)
		sections[i], lines[i].text = names[number], text
	}
	return lines, sections
}

func withSections(text string, numbers map[string]string) []string {
	number := func(name string) string {
		if _, known := numbers[name]; !known {
			numbers[name] = strconv.Itoa(len(numbers))
		}
		return numbers[name]
	}
	lines := split(text)
	if !laidOut(lines) {
		for i, l := range lines {
			lines[i] = number(otherLayout) + sectionEnd + l
		}
		return lines
	}
	section := ""
	for i, l := range lines {
		if isHeader(l) {
			section = number(sectionOf(l))
		}
		lines[i] = section + sectionEnd + l
	}
	return lines
}

func laidOut(lines []string) bool {
	var found []string
	inline := false
	for _, l := range lines {
		switch {
		case isHeader(l):
			name := sectionOf(l)
			found = append(found, name)
			inline = l != name+":" && !strings.HasPrefix(l, fileSection)
		case inline && l != "":
			return false
		}
	}
	return len(found) >= len(jobSections) && slices.Equal(found[:len(jobSections)], jobSections) &&
		!slices.ContainsFunc(found[len(jobSections):], func(s string) bool { return !strings.HasPrefix(s, fileSection) })
}

func isHeader(line string) bool {
	return line != "" && !strings.HasPrefix(line, unchanged)
}

func sectionOf(header string) string {
	if sum := strings.LastIndex(header, fileSum); sum >= 0 && strings.HasPrefix(header, fileSection) {
		return header[:sum]
	}
	name, _, _ := strings.Cut(header, ":")
	return name
}
