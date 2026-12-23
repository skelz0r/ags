package notify_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/skelz0r/ags/internal/notify"
)

func fakeClient(t *testing.T) (notify.Navette, func() string) {
	t.Helper()
	dir := t.TempDir()
	received := filepath.Join(dir, "description")
	script := "#!/bin/sh\nwhile [ $# -gt 0 ]; do\n  if [ \"$1\" = --description ]; then printf %s \"$2\" > '" + received + "'; fi\n  shift\ndone\n"
	if err := os.WriteFile(filepath.Join(dir, notify.NavetteProgram), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"PATH": dir + ":/usr/bin:/bin", "HOME": dir}
	return notify.Navette{Getenv: func(key string) string { return env[key] }}, func() string {
		data, err := os.ReadFile(received)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
}

func TestADescriptionTooLongOrHoldingNULStillReachesTheInbox(t *testing.T) {
	navette, received := fakeClient(t)
	item := notify.NavetteItem{Key: "ags:proj:check", Title: "check\x00", Status: "waiting", Description: "read\x00 errors\n" + strings.Repeat("é", 1_000_000)}
	if err := navette.Post(context.Background(), item); err != nil {
		t.Fatalf("expected the item posted, got %v", err)
	}
	got := received()
	if !strings.HasPrefix(got, "read errors\n") || len(got) > 100_000 || !utf8.ValidString(got) || !strings.HasSuffix(got, "Texte coupé, trop long pour l'inbox.") {
		t.Fatalf("expected the start of the text and a note, within navette's limit, got %d bytes ending with %q", len(got), got[len(got)-60:])
	}
}

func TestAnItemTheSystemCannotPassToTheClientIsRefusedAloneNotAnOutage(t *testing.T) {
	navette, _ := fakeClient(t)
	err := navette.Post(context.Background(), notify.NavetteItem{Key: "ags:proj:check", Title: strings.Repeat("x", 8<<20), Status: "waiting"})
	var refused *notify.RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("expected a refusal of this item only, got %v", err)
	}
}
