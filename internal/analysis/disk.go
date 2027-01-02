package analysis

import (
	"crypto/sha256"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/hashicorp/hcl/v2"
	"github.com/mkusaka/tfck/internal/builtin"
)

// Disk is one view of the files that a command reads. The analyses of several
// roots and of their cases share it, so they agree on the source and read it
// once. The zero value is ready to use.
type Disk struct {
	files, dirs, links, manifests, locks, prints memo
	functions                                    builtin.Reads
	pure                                         pureValues
	syntax                                       memo       // Parsed files by name and content.
	facts                                        syntaxMemo // About these files.
	Costs                                        *Costs     // Optional.
}

func (d *Disk) ReadFile(path string) ([]byte, error) {
	return once(&d.files, path, func() ([]byte, error) { return os.ReadFile(path) })
}

// ReadDir lists a link to a file as that file, since Terraform reads it too.
func (d *Disk) ReadDir(path string) ([]os.DirEntry, error) {
	return once(&d.dirs, path, func() ([]os.DirEntry, error) {
		entries, err := os.ReadDir(path)
		for i, e := range entries {
			if e.Type()&os.ModeSymlink == 0 {
				continue
			}
			if info, err := os.Stat(filepath.Join(path, e.Name())); err == nil && info.Mode().IsRegular() {
				entries[i] = fs.FileInfoToDirEntry(info)
			}
		}
		return entries, err
	})
}

type syntaxTree struct {
	file        *hcl.File
	diagnostics hcl.Diagnostics
}

// parsed keeps a syntax tree for other roots that see the same file under the
// same name, such as the module that all examples call.
func (d *Disk) parsed(name string, src []byte, parse func() (*hcl.File, hcl.Diagnostics)) (*hcl.File, hcl.Diagnostics) {
	digest := sha256.Sum256(src)
	t, _ := once(&d.syntax, name+"\x00"+string(digest[:]), func() (syntaxTree, error) {
		f, ds := parse()
		return syntaxTree{f, ds}, nil
	})
	return t.file, t.diagnostics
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

// readDir lists a directory below the root with the files of an editor.
func (m *module) readDir(dir string) ([]os.DirEntry, error) {
	entries, err := m.Disk.ReadDir(filepath.Join(m.rootDir, dir))
	if len(m.Files) == 0 {
		return entries, err
	}
	merged := map[string]os.DirEntry{}
	for _, e := range entries {
		merged[e.Name()] = e
	}
	for _, name := range sorted(m.Files) {
		rel, ok := strings.CutPrefix(name, strings.TrimPrefix(filepath.ToSlash(filepath.Clean(dir))+"/", "./"))
		if !ok || !safeFile(name) {
			continue
		}
		name, _, below := strings.Cut(rel, "/")
		if m.Files[filepath.ToSlash(filepath.Join(dir, name))] == nil && !below {
			delete(merged, name) // Deleted in the editor.
		} else if merged[name] == nil {
			merged[name], err = openEntry{name, below}, nil
		}
	}
	out := make([]os.DirEntry, 0, len(merged))
	for _, name := range sorted(merged) {
		out = append(out, merged[name])
	}
	return out, err
}

// rebaseFiles names the files of an editor relative to another root.
func rebaseFiles(files map[string][]byte, from, to string) map[string][]byte {
	if files == nil {
		return nil
	}
	out := make(map[string][]byte, len(files))
	for name, b := range files {
		if rel, err := filepath.Rel(to, filepath.Join(from, filepath.FromSlash(name))); err == nil {
			out[filepath.ToSlash(rel)] = b
		}
	}
	return out
}

// openEntry is a file or directory that only an editor has.
type openEntry struct {
	name string
	dir  bool
}

func (e openEntry) Name() string               { return e.name }
func (e openEntry) IsDir() bool                { return e.dir }
func (e openEntry) Info() (os.FileInfo, error) { return nil, os.ErrNotExist }
func (e openEntry) Type() os.FileMode {
	if e.dir {
		return os.ModeDir
	}
	return 0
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
