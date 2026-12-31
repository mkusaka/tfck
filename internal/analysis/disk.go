package analysis

import (
	"os"
	"path/filepath"
	"sync"
)

// diskFiles is one view of the files that an analysis reads. The analyses of
// its cases share the view, so they agree on the source and read it once.
type diskFiles struct {
	mu    sync.Mutex
	files map[string][]byte
	dirs  map[string][]os.DirEntry
}

func (d *diskFiles) readFile(path string) ([]byte, error) {
	return readOnce(d, func() *map[string][]byte { return &d.files }, path, os.ReadFile)
}

func (d *diskFiles) readDir(path string) ([]os.DirEntry, error) {
	return readOnce(d, func() *map[string][]os.DirEntry { return &d.dirs }, path, os.ReadDir)
}

// source prefers an open editor buffer to the file.
func (m *module) source(name string) ([]byte, error) {
	if b, open := m.Files[name]; open {
		if b == nil {
			return nil, os.ErrNotExist
		}
		return b, nil
	}
	return m.disk.readFile(filepath.Join(m.rootDir, filepath.FromSlash(name)))
}

func readOnce[T any](d *diskFiles, files func() *map[string]T, path string, read func(string) (T, error)) (T, error) {
	known := files()
	d.mu.Lock()
	v, ok := (*known)[path]
	d.mu.Unlock()
	if ok {
		return v, nil
	}
	v, err := read(path)
	if err != nil {
		return v, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if *known == nil {
		*known = map[string]T{}
	}
	(*known)[path] = v
	return v, nil
}
