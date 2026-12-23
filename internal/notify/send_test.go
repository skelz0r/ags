package notify

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skelz0r/ags/internal/config"
)

func sentWith(t *testing.T, program, title, message string) []string {
	t.Helper()
	dir := t.TempDir()
	record := filepath.Join(dir, "args")
	script := "#!/bin/sh\nprintf '%s\\036' \"$@\" > '" + record + "'\n"
	if err := os.WriteFile(filepath.Join(dir, program), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	machine := &config.Machine{Notifications: config.Notifications{On: []string{"failed"}, Channels: []string{config.ChannelDesktop}}}
	Desktop{Machine: func() *config.Machine { return machine }}.Notify("failed", title, message)
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("%s was not called: %v", program, err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x1e"), "\x1e")
}
