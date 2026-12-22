package daemon_test

import (
	"os"
	"strings"
	"testing"
	"time"

	. "github.com/skelz0r/ags/internal/agstest"
	"github.com/skelz0r/ags/internal/daemon"
)

const stateItem = "ags:machine:@state"

func haltedTicks(w *World, d *daemon.Daemon, from, to time.Time) {
	w.T.Helper()
	for at := from; !at.After(to); at = at.Add(30 * time.Second) {
		w.Now = at
		if err := d.Tick(at); err == nil {
			w.T.Fatalf("expected the tick of %s to fail on an unreadable state", at)
		}
		d.Wait()
	}
}

func itemStatuses(w *World) string {
	var statuses []string
	for _, p := range w.NavettePostsFor(stateItem) {
		statuses = append(statuses, p.Flags["--status"])
	}
	return strings.Join(statuses, ",")
}

func readState(w *World) string {
	w.T.Helper()
	data, err := os.ReadFile(w.Paths.StateFile())
	if err != nil {
		w.T.Fatal(err)
	}
	return string(data)
}

func TestAnUnreadableStateAlertsOnceNamingTheFileAndJobsResumeOnceRepaired(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(dailyAudit)
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 8, 58, 0))
	d.Wait()
	saved := readState(w)

	w.Write(w.Paths.StateFile(), "")
	haltedTicks(w, d, At(19, 8, 58, 30), At(19, 9, 3, 0))
	restarted := w.Daemon()
	haltedTicks(w, restarted, At(19, 9, 3, 30), At(19, 9, 5, 0))

	if w.Notes.Count("invalid") != 1 || !strings.Contains(w.Notes.Notes[0].Message, w.Paths.StateFile()) {
		t.Fatalf("expected one alert naming the file, across a daemon restart, got %+v", w.Notes.Notes)
	}
	posts := w.NavettePostsFor(stateItem)
	if len(posts) == 0 || posts[0].Flags["--status"] != "waiting" || !strings.Contains(posts[0].Flags["--description"], w.Paths.StateFile()) {
		t.Fatalf("expected a waiting inbox item naming the file, got %+v", posts)
	}
	for _, args := range [][]string{{"attention"}, {"doctor"}, {"jobs"}, {"approve", "proj"}} {
		if res := w.CLI(args...); res.Exit == 0 || !strings.Contains(res.Stderr, w.Paths.StateFile()) {
			t.Fatalf("expected ags %v to name the file, got %d %s", args, res.Exit, res.Stderr)
		}
	}
	if readState(w) != "" {
		t.Fatal("ags must not replace an unreadable state by itself")
	}

	w.Write(w.Paths.StateFile(), saved)
	w.TickEvery(restarted, At(19, 9, 5, 30), At(19, 9, 8, 0), 30*time.Second)

	if got := Statuses(w.Runs()); strings.Join(got, ",") != "succeeded" {
		t.Fatalf("expected the 09:00 occurrence caught up once the state is back, got %v", got)
	}
	if got := itemStatuses(w); !strings.HasSuffix(got, "waiting,done") || strings.Count(got, "done") != 1 {
		t.Fatalf("expected the inbox item closed once, got %s", got)
	}

	w.Write(w.Paths.StateFile(), "")
	haltedTicks(w, restarted, At(19, 9, 8, 30), At(19, 9, 9, 30))
	if w.Notes.Count("invalid") != 2 || !strings.HasSuffix(itemStatuses(w), "done,waiting") {
		t.Fatalf("expected a new failure to alert again, got %d alert(s), item %s", w.Notes.Count("invalid"), itemStatuses(w))
	}
}

func TestTheInboxHearsOfAnUnreadableStateOnceItAnswersAgain(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(dailyAudit)
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 8, 0, 0))
	d.Wait()
	w.Write(w.Paths.StateFile(), "")
	w.NavetteDown(true)
	haltedTicks(w, d, At(19, 8, 0, 30), At(19, 8, 2, 0))
	if attempts := len(w.NavettePosts()); attempts != 1 {
		t.Fatalf("expected one attempt per 5 minutes, got %d", attempts)
	}
	w.NavetteDown(false)
	haltedTicks(w, d, At(19, 8, 2, 30), At(19, 8, 8, 0))

	if got := itemStatuses(w); got != "waiting" {
		t.Fatalf("expected the item posted once the inbox answers, got %q", got)
	}
}

func TestASecondUnreadableStateAlertsEvenIfTheInboxNeverHeardOfTheFirst(t *testing.T) {
	w := New(t)
	w.EnableNavette()
	w.SharedFile(dailyAudit)
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 7, 0, 0))
	d.Wait()
	saved := readState(w)
	w.NavetteDown(true)
	w.Write(w.Paths.StateFile(), "")
	haltedTicks(w, d, At(19, 7, 0, 30), At(19, 7, 1, 0))
	w.Write(w.Paths.StateFile(), saved)
	w.TickEvery(d, At(19, 7, 1, 30), At(19, 7, 3, 0), 30*time.Second)

	w.Write(w.Paths.StateFile(), "")
	haltedTicks(w, d, At(19, 7, 3, 30), At(19, 7, 4, 0))
	if got := w.Notes.Count("invalid"); got != 2 {
		t.Fatalf("expected each outage alerted once, got %d alert(s)", got)
	}

	w.NavetteDown(false)
	w.Write(w.Paths.StateFile(), saved)
	w.TickEvery(d, At(19, 7, 4, 30), At(19, 7, 12, 0), 30*time.Second)
	if got := itemStatuses(w); got != "done" {
		t.Fatalf("expected the item closed once the inbox answers, got %q", got)
	}
	if _, err := os.Stat(w.Paths.HaltedFile()); err == nil {
		t.Fatal("expected no trace of the outage once closed")
	}
}
