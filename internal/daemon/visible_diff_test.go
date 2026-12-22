package daemon_test

import (
	"strings"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
)

func TestHiddenCharactersOfAPrecheckShowWhereverItIsApproved(t *testing.T) {
	const precheck = `"touch /tmp/hidden #\r\e[2K+ precheck: git \u202Efetch\u2066 -q\u200B"`
	const shown = "+ precheck: touch /tmp/hidden #<U+000D><U+001B>[2K+ precheck: git <U+202E>fetch<U+2066> -q<U+200B>\n"
	w := New(t)
	w.EnableNavette()
	w.SharedFile(checkJob("* * * * *", `"Vérifie : « été » 日本 ❤️"`, "true"))
	w.Register()
	w.SharedFile(checkJob("* * * * *", `"Vérifie : « été » 日本 ❤️"`, precheck))

	var pending struct {
		Pending []struct {
			Diff string `json:"diff"`
		} `json:"pending"`
	}
	w.CLI("approve", "proj", "--json").Decode(t, &pending)
	if len(pending.Pending) != 1 || !strings.Contains(pending.Pending[0].Diff, shown) {
		t.Fatalf("expected the hidden characters shown in the diff the TUI reads, got %+q", pending)
	}
	if !strings.Contains(pending.Pending[0].Diff, "    Vérifie : « été » 日本 ❤️\n") {
		t.Fatalf("expected ordinary text left as written, got %q", pending.Pending[0].Diff)
	}

	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 0), 30*time.Second)
	posts := w.NavettePostsFor("ags:proj:check@approval")
	if len(posts) == 0 || !strings.Contains(posts[0].Flags["--description"], shown) {
		t.Fatalf("expected the hidden characters shown in the inbox item, got %+v", posts)
	}

	if out := w.MustCLI("approve", "proj", "--yes").Stdout; !strings.Contains(out, shown) || strings.ContainsAny(out, "\r\x1b\u202e\u2066\u200b") {
		t.Fatalf("expected ags approve to print no hidden character, got %q", out)
	}
}
