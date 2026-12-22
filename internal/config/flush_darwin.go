package config

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func flushBeforeRename(f *os.File) error {
	_, err := unix.FcntlInt(f.Fd(), unix.F_BARRIERFSYNC, 0)
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOTTY) {
		return f.Sync()
	}
	return err
}
