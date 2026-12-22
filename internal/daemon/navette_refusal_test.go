package daemon_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
)

const twoBrokenJobs = `version: 1
timezone: Europe/Paris
jobs:
  audit:
    schedule: "0 10 * * *"
    precheck: "test -e fixed || exit 3"
    prompt: Audit.
  zebra:
    schedule: "0 10 * * *"
    precheck: "test -e fixed || exit 3"
    prompt: Zebra.
`

func attemptsFor(w *World, key string) int {
	n := 0
	for _, p := range w.NavettePosts() {
		if p.Flags["--key"] == key {
			n++
		}
	}
	return n
}

func TestAnItemNavetteRefusesLetsTheNextOnesThroughAtTheSameTick(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(twoBrokenJobs)
	w.Register()
	w.NavetteRefuses("ags:proj:audit")
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 30), 30*time.Second)

	onlyPost(t, w.NavettePostsFor("ags:proj:zebra"), "waiting")
	first := attemptsFor(w, "ags:proj:audit")
	if first == 0 {
		t.Fatalf("expected the refused item to be tried before the valid one")
	}
	w.TickEvery(d, At(19, 10, 1, 0), At(19, 10, 58, 0), 30*time.Second)
	if n := attemptsFor(w, "ags:proj:audit"); n != first {
		t.Fatalf("a refused item is left alone for an hour, got %d more attempts", n-first)
	}
	if n := strings.Count(daemonLog(t, w), "ags:proj:audit refused"); n != 1 {
		t.Fatalf("expected the refusal logged once, got %d:\n%s", n, daemonLog(t, w))
	}

	doctor, attention := w.CLI("doctor"), w.CLI("attention")
	for name, res := range map[string]Result{"doctor": doctor, "attention": attention} {
		if !strings.Contains(res.Stdout, "navette refuses the inbox item ags:proj:audit (waiting): Certains champs ne sont pas valides.") {
			t.Fatalf("expected ags %s to show the refusal, got:\n%s", name, res.Stdout)
		}
	}

	w.NavetteRefuses("nothing")
	w.TickEvery(d, At(19, 10, 58, 30), At(19, 11, 2, 0), 30*time.Second)
	onlyPost(t, w.NavettePostsFor("ags:proj:audit"), "waiting")
	if res := w.CLI("attention"); strings.Contains(res.Stdout, "navette refuses") {
		t.Fatalf("an item finally accepted is no longer listed as refused, got:\n%s", res.Stdout)
	}
}

func TestARefusalIsForgottenOnceItsProblemIsGone(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(brokenPrecheck)
	w.Register()
	w.NavetteRefuses("ags:proj:check")
	d := w.Daemon()
	w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 1, 0), 30*time.Second)
	if res := w.CLI("attention"); !strings.Contains(res.Stdout, "navette refuses") {
		t.Fatalf("expected the refusal listed, got:\n%s", res.Stdout)
	}
	w.Write("fixed", "")
	w.TickEvery(d, At(19, 10, 2, 0), At(19, 10, 4, 0), 30*time.Second)
	if res := w.CLI("attention"); strings.Contains(res.Stdout, "navette refuses") {
		t.Fatalf("expected the refusal gone with the problem, got:\n%s", res.Stdout)
	}
}

func TestAProjectNavetteCannotDispatchToGetsItsItemsWithoutActions(t *testing.T) {
	for name, place := range map[string]func(w *World) string{
		"project on the home directory": func(w *World) string { return w.Home },
		"project outside of it":         func(w *World) string { return w.ProjectDir },
	} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			w.EnableNavette()
			w.NavetteDispatchesUnder(w.Home)
			dir := place(w)
			w.Write(filepath.Join(dir, ".ags.yml"), strings.Replace(brokenPrecheck, `"* * * * *"`, `"0 10 * * *"`, 1))
			w.MustCLI("add", dir, "--name", "proj", "--approve")
			d := w.Daemon()
			w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 0, 30), 30*time.Second)

			post := onlyPost(t, w.NavettePostsFor("ags:proj:check"), "waiting")
			if post.Flags["--target"] != "" || len(optionsOf(post)) != 0 {
				t.Fatalf("expected the item without target nor options, got %v", post.Args)
			}
			if text := post.Flags["--description"]; !strings.Contains(text, "sans bouton") || !strings.Contains(text, "dispatch_roots") {
				t.Fatalf("expected the item to say why it has no button, got:\n%s", text)
			}
			w.TickEvery(d, At(19, 10, 1, 0), At(19, 13, 0, 0), 30*time.Second)
			if posts := w.NavettePostsFor("ags:proj:check"); len(posts) != 1 {
				t.Fatalf("the same item is not posted again while navette refuses its target, got %d posts", len(posts))
			}

			w.NavetteDispatchesUnder(w.Root)
			w.TickEvery(d, At(19, 13, 0, 30), At(19, 14, 2, 0), 30*time.Second)
			upgraded := onlyPost(t, w.NavettePostsFor("ags:proj:check")[1:], "waiting")
			if len(optionsOf(upgraded)) != 2 {
				t.Fatalf("once navette takes the target, the item gets its actions, got %v", upgraded.Args)
			}
		})
	}
}

func TestAnOutageStopsTheTickAfterOneAttemptAndEverythingGoesOutOnceItEnds(t *testing.T) {
	for name, message := range map[string]string{
		"server unreachable": NavetteUnavailable,
		"no answer":          "POST /api/v1/items : pas de réponse du serveur (Net::ReadTimeout), la requête a peut-être abouti : vérifie avant de la relancer",
		"name not resolved":  "POST /api/v1/items : SocketError getaddrinfo: nodename nor servname provided",
		"token revoked":      "Token absent, inconnu ou révoqué : crée un appareil depuis ta page compte.",
	} {
		t.Run(name, func(t *testing.T) {
			w := New(t)
			w.EnableNavette()
			w.SharedFile(twoBrokenJobs)
			w.Register()
			w.NavetteFailsWith(message)
			d := w.Daemon()
			w.TickEvery(d, At(19, 9, 59, 30), At(19, 10, 4, 0), 30*time.Second)
			if n := len(w.NavettePosts()); n != 1 {
				t.Fatalf("expected a single attempt for both items, got %d", n)
			}
			w.TickEvery(d, At(19, 10, 4, 30), At(19, 10, 9, 0), 30*time.Second)
			if n := len(w.NavettePosts()); n != 2 {
				t.Fatalf("expected one more attempt 5 minutes later, got %d in all", n)
			}
			if res := w.CLI("attention"); strings.Contains(res.Stdout, "navette refuses") {
				t.Fatalf("an outage is not a refusal, got:\n%s", res.Stdout)
			}

			w.NavetteDown(false)
			w.TickEvery(d, At(19, 10, 9, 30), At(19, 10, 16, 0), 30*time.Second)
			onlyPost(t, w.NavettePostsFor("ags:proj:audit"), "waiting")
			onlyPost(t, w.NavettePostsFor("ags:proj:zebra"), "waiting")
		})
	}
}
