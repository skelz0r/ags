package daemon_test

import (
	"strings"
	"testing"

	. "github.com/skelz0r/ags/internal/agstest"
)

type pendingApprovals struct {
	Pending []struct {
		Diff string `json:"diff"`
	} `json:"pending"`
}

func TestCharactersThatLookLikeNothingOrLikeASpaceShowInWhatIsApproved(t *testing.T) {
	for name, c := range map[string]struct{ written, shown string }{
		"variation selector":                 {`sh bin/check\uFE00`, "sh bin/check<U+FE00>"},
		"emoji selector on a digit":          {`sh bin/check1\uFE0F`, "sh bin/check1<U+FE0F>"},
		"mongolian selector":                 {`sh bin/check\u180B`, "sh bin/check<U+180B>"},
		"em space":                           {`sh bin/check\u2003`, "sh bin/check<U+2003>"},
		"no-break space":                     {`sh bin/check\u00A0`, "sh bin/check<U+00A0>"},
		"narrow no-break space":              {`sh bin/check\u202F:`, "sh bin/check<U+202F>:"},
		"blank braille":                      {`sh bin/check\u2800`, "sh bin/check<U+2800>"},
		"blank musical note":                 {`sh bin/check\U0001D159`, "sh bin/check<U+1D159>"},
		"selector on a symbol without emoji": {`sh bin/check☰\uFE0F`, "sh bin/check☰<U+FE0F>"},
		"written like an escaped character":  {`echo a<U+00A0>b`, "echo a<U+003C>U+00A0>b"},
		"mark of a wrapped line":             {`echo ↪ b`, "echo <U+21AA> b"},
		"emoji":                              {`echo ❤️ ⚠️ ✅ été`, "echo ❤️ ⚠️ ✅ été"},
	} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			w.SharedFile(checkJob("* * * * *", "Check.", `"`+c.written+`"`))
			w.MustCLI("add", w.ProjectDir, "--name", "proj")
			var shown pendingApprovals
			w.CLI("approve", "proj", "--json").Decode(t, &shown)
			if !strings.Contains(shown.Pending[0].Diff, "+ precheck: "+c.shown+"\n") {
				t.Fatalf("expected %q in the diff, got %+q", c.shown, shown.Pending[0].Diff)
			}
		})
	}
}
