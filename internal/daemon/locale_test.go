package daemon_test

import (
	"strings"
	"testing"

	. "github.com/skelz0r/ags/internal/agstest"
)

func withoutLocale(t *testing.T) {
	t.Setenv("LC_ALL", "")
	t.Setenv("LC_CTYPE", "")
	t.Setenv("LANG", "")
}

func TestAPrecheckAndItsCommandRunUnderAUTF8LocaleWhenTheDaemonHasNone(t *testing.T) {
	withoutLocale(t)
	w := New(t)
	w.Write(w.Paths.MachineConfig(), withCommand(`  locale:
    argv: ["sh", "-c", "cat > /dev/null; echo \"$LC_ALL\""]
    report_within: never
`))
	w.SharedFile(weeklyAudit("    command: locale\n    precheck: 'test \"$LC_ALL\" = en_US.UTF-8 || { echo \"locale $LC_ALL\"; exit 1; }'\n"))
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 9, 29, 40))
	w.Tick(d, At(19, 9, 30, 10))
	d.Wait()

	runs := w.Runs()
	if runs[0].Status != "succeeded" {
		t.Fatalf("expected the precheck to see a UTF-8 locale, got %+v", runs[0])
	}
	if stdout := w.Show(runs[0].ID)["stdout"]; stdout != "en_US.UTF-8\n" {
		t.Fatalf("expected the command to run under a UTF-8 locale, got %q", stdout)
	}
}

func TestTheLocaleACommandSetsInTheMachineConfigWins(t *testing.T) {
	withoutLocale(t)
	w := New(t)
	w.Write(w.Paths.MachineConfig(), withCommand(`  french:
    argv: ["sh", "-c", "cat > /dev/null; echo \"${LC_ALL:-unset} $LANG\""]
    report_within: never
    env:
      LANG: fr_FR.UTF-8
`))
	w.SharedFile(weeklyAudit("    command: french\n"))
	w.Register()
	d := w.Daemon()
	w.Tick(d, At(19, 9, 29, 40))
	w.Tick(d, At(19, 9, 30, 10))
	d.Wait()

	if stdout := w.Show(w.Runs()[0].ID)["stdout"]; strings.TrimSpace(stdout.(string)) != "unset fr_FR.UTF-8" {
		t.Fatalf("expected the command's own LANG kept and no LC_ALL over it, got %q", stdout)
	}
}

func withCommand(command string) string {
	return strings.Replace(MachineConfig, "commands:\n", "commands:\n"+command, 1)
}
