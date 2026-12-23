package config

import (
	"fmt"
	"slices"
	"strings"

	"github.com/skelz0r/ags/internal/diff"
)

const (
	maxIssues      = 50
	messageStart   = 300
	messageEnd     = 200
	messageElision = " […] "
)

type Issue struct {
	File    string `json:"file"`
	Line    int    `json:"line,omitempty"`
	Message string `json:"message"`

	transient  bool
	trackedSum string
}

func (i Issue) String() string {
	where := i.File
	if i.Line > 0 {
		where = fmt.Sprintf("%s:%d", i.File, i.Line)
	}
	return diff.Fold(where + ": " + i.Message)
}

type Issues []Issue

func (is Issues) Error() string {
	lines := make([]string, len(is))
	for i, issue := range is {
		lines[i] = issue.String()
	}
	return strings.Join(lines, "\n")
}

func (is Issues) Transient() bool {
	return slices.ContainsFunc(is, func(i Issue) bool { return i.transient })
}

func (is Issues) TrackedLocalSum() string {
	for _, i := range is {
		if i.trackedSum != "" {
			return i.trackedSum
		}
	}
	return ""
}

func (is *Issues) add(file string, line int, format string, args ...any) {
	if len(*is) <= maxIssues {
		is.push(Issue{File: file, Line: line, Message: shortened(fmt.Sprintf(format, args...))})
	}
}

func (is *Issues) merge(others Issues) {
	for _, issue := range others {
		is.push(issue)
	}
}

func (is *Issues) push(issue Issue) {
	switch {
	case len(*is) < maxIssues:
		*is = append(*is, issue)
	case len(*is) == maxIssues:
		*is = append(*is, Issue{File: issue.File, Message: fmt.Sprintf("more than %d problems, the others are not listed", maxIssues)})
	}
}

func shortened(message string) string {
	runes := []rune(message)
	if len(runes) <= messageStart+messageEnd {
		return message
	}
	return string(runes[:messageStart]) + messageElision + string(runes[len(runes)-messageEnd:])
}
