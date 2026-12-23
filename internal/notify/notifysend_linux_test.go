package notify

import "testing"

func TestTheAlertBodyIsShownAsTextNotMarkup(t *testing.T) {
	args := sentWith(t, "notify-send", "ags: proj/job failed", `<a href="https://example.com">a & b</a>`)

	if body := args[len(args)-1]; body != `&lt;a href="https://example.com"&gt;a &amp; b&lt;/a&gt;` {
		t.Fatalf("expected the markup escaped, got %q", body)
	}
}

func TestABackslashInTheAlertBodyIsShownAsTyped(t *testing.T) {
	args := sentWith(t, "notify-send", "ags: proj/job failed", `C:\temp \074b\076`)

	if body := args[len(args)-1]; body != `C:\\temp \\074b\\076` {
		t.Fatalf("expected each backslash doubled for notify-send, got %q", body)
	}
}
