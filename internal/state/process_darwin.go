package state

import (
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

func startOf(pid int) processStart {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(info.Proc.P_pid) != pid {
		return processStart{}
	}
	started := info.Proc.P_starttime
	return processStart{
		identity: fmt.Sprintf("%d.%06d", started.Sec, started.Usec),
		at:       time.Unix(started.Sec, int64(started.Usec)*1000),
	}
}
