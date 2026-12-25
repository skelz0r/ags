package state

import (
	"os"
	"sync"
	"time"
)

const settledAfter = 2 * time.Second

type RunCache struct {
	mu    sync.Mutex
	files map[string]cachedFile
	dirs  map[string]cachedDir
}

type cachedFile struct {
	info os.FileInfo
	data []byte
}

type cachedDir struct {
	info  os.FileInfo
	names []string
}

func unchanged(before, now os.FileInfo) bool {
	return os.SameFile(before, now) && before.Size() == now.Size() && before.ModTime().Equal(now.ModTime())
}

func settled(info os.FileInfo) bool {
	return time.Since(info.ModTime()) > settledAfter
}

func NewRunCache() *RunCache {
	return &RunCache{files: map[string]cachedFile{}, dirs: map[string]cachedDir{}}
}

func (c *RunCache) read(file string) ([]byte, error) {
	if c == nil {
		return os.ReadFile(file)
	}
	info, err := os.Stat(file)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if known, ok := c.files[file]; ok && unchanged(known.info, info) {
		return known.data, nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	if settled(info) {
		c.files[file] = cachedFile{info: info, data: data}
	}
	return data, nil
}

func (c *RunCache) list(dir string) ([]string, error) {
	if c == nil {
		return namesIn(dir)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if known, ok := c.dirs[dir]; ok && unchanged(known.info, info) {
		return known.names, nil
	}
	names, err := namesIn(dir)
	if err != nil {
		return nil, err
	}
	if settled(info) {
		c.dirs[dir] = cachedDir{info: info, names: names}
	}
	return names, nil
}

func namesIn(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	return names, nil
}

func (c *RunCache) keepOnly(files, dirs []string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	keep(c.files, files)
	keep(c.dirs, dirs)
}

func keep[V any](entries map[string]V, paths []string) {
	present := make(map[string]bool, len(paths))
	for _, path := range paths {
		present[path] = true
	}
	for path := range entries {
		if !present[path] {
			delete(entries, path)
		}
	}
}
