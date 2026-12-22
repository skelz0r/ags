package config

import "os"

func flushBeforeRename(f *os.File) error { return f.Sync() }
