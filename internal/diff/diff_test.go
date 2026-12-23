package diff_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/skelz0r/ags/internal/diff"
)

func numbered(prefix string, count int) string {
	var b strings.Builder
	for i := range count {
		fmt.Fprintf(&b, "%s %d\n", prefix, i)
	}
	return b.String()
}

func TestARewriteTooLongToCompareStillShowsEveryLine(t *testing.T) {
	const count = 100_000
	before, after := numbered("old", count), numbered("new", count)
	for name, shown := range map[string]string{"lines": diff.ApprovalLines(before, after), "hunks": diff.Hunks(before, after, 3)} {
		if removed, added := strings.Count(shown, "- old "), strings.Count(shown, "+ new "); removed != count || added != count {
			t.Fatalf("%s: expected all %d lines removed and added, got %d and %d", name, count, removed, added)
		}
	}
}

func TestAOneLineChangeInALongTextShowsOnlyThatLine(t *testing.T) {
	const count = 100_000
	before := numbered("line", count)
	after := strings.Replace(before, "line 50000\n", "changed\n", 1)
	expected := "@@ -50000,3 +50000,3 @@\n  line 49999\n- line 50000\n+ changed\n  line 50001\n"
	if got := diff.Hunks(before, after, 1); got != expected {
		t.Fatalf("expected %q, got %q", expected, got)
	}
}
