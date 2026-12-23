package config

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

const fileLimit = 64 * 1024

var errNotRegular = errors.New("not a regular file")

func readRegular(path string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errNotRegular
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if info, err = file.Stat(); err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errNotRegular
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	return data, withinLimit(data, limit)
}

func withinLimit(data []byte, limit int64) error {
	if int64(len(data)) > limit {
		return fmt.Errorf("over %d KiB, too long to review", limit/1024)
	}
	return nil
}
