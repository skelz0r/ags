package notify

import (
	"context"
	"os/exec"
	"time"

	"github.com/skelz0r/ags/internal/config"
	"github.com/skelz0r/ags/internal/diff"
)

const sendTimeout = 5 * time.Second

type Desktop struct {
	Machine func() *config.Machine
}

func (n Desktop) Notify(event, title, message string) {
	if !n.Machine().Notifies(config.ChannelDesktop, event) {
		return
	}
	send(diff.VisibleLine(title), diff.VisibleLine(message))
}

func run(program string, args ...string) {
	ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
	defer cancel()
	exec.CommandContext(ctx, program, args...).Run()
}
