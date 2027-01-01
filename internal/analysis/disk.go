package analysis

import (
	"os"
	"path/filepath"
	"sync"

	"github.com/mkusaka/tfck/internal/builtin"
)

// Disk is one view of the files that a command reads. The analyses of several
// roots and of their cases share it, so they agree on the source and read it
// once. The zero value is ready to use.
type Disk struct {
	files, dirs, links, manifests, locks memo
	functions                            builtin.Reads
}

func (d *Disk) ReadFile(path string) ([]byte, error) {
	return once(&d.files, path, func() ([]byte, error) { return os.ReadFile(path) })
}

func (d *Disk) ReadDir(path string) ([]os.DirEntry, error) {
	return once(&d.dirs, path, func() ([]os.DirEntry, error) { return os.ReadDir(path) })
}

func (d *Disk) evalSymlinks(path string) (string, error) {
	return once(&d.links, path, func() (string, error) { return filepath.EvalSymlinks(path) })
}

// source prefers an open editor buffer to the file.
func (m *module) source(name string) ([]byte, error) {
	if b, open := m.Files[name]; open {
		if b == nil {
			return nil, os.ErrNotExist
		}
		return b, nil
	}
	return m.Disk.ReadFile(filepath.Join(m.rootDir, filepath.FromSlash(name)))
}

// memo keeps the first result for each key. Callers that ask at the same time
// wait for it.
type memo struct{ entries sync.Map }

func once[T any](m *memo, key string, read func() (T, error)) (T, error) {
	type result struct {
		value T
		err   error
	}
	entry, ok := m.entries.Load(key)
	if !ok {
		entry, _ = m.entries.LoadOrStore(key, sync.OnceValue(func() any {
			v, err := read()
			return result{v, err}
		}))
	}
	r := entry.(func() any)().(result)
	return r.value, r.err
}
