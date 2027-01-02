package analysis

import (
	"crypto/sha256"
	"errors"
	"fmt"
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
	files, dirs, links, manifests, locks, prints, digests memo
	functions                                             builtin.Reads
	pure                                                  pureValues
	syntax                                                memo       // Parsed files by name and content.
	facts                                                 syntaxMemo // About these files.
	Costs                                                 *Costs     // Optional.

	parent *Disk     // Holds all of the above instead, except functions.
	seen   *sync.Map // Digests by look. See Watch.
}

// Seen is what an analysis found on the disk: a digest for each look, also for
// what was missing. Another analysis that would find the same has the same
// result.
type Seen map[builtin.Look][sha256.Size]byte

// Names of looks besides those of file functions.
const (
	lookFile    = "read"
	lookDir     = "list"
	lookLink    = "resolve"
	lookLinked  = "linked"
	lookModules = "modules"
	lookLock    = "lock"
)

// Watch returns a view of the disk that records what is looked at through it.
func (d *Disk) Watch() *Disk {
	d = d.shared()
	w := &Disk{parent: d, seen: new(sync.Map), Costs: d.Costs}
	w.functions = d.functions.Watch(w.note)
	return w
}

func (d *Disk) shared() *Disk {
	if d.parent != nil {
		return d.parent
	}
	return d
}

func (d *Disk) note(at builtin.Look, digest func() [sha256.Size]byte) {
	if d.seen == nil {
		return
	}
	if _, known := d.seen.Load(at); !known {
		sum, _ := once(&d.parent.digests, fmt.Sprintf("%q", at), func() ([sha256.Size]byte, error) { return digest(), nil })
		d.seen.Store(at, sum)
	}
}

// Seen returns what was looked at through a view from Watch.
func (d *Disk) Seen() Seen {
	out := Seen{}
	d.seen.Range(func(at, sum any) bool {
		out[at.(builtin.Look)] = sum.([sha256.Size]byte)
		return true
	})
	return out
}

// Same reports whether all looks would find the same now.
func (d *Disk) Same(seen Seen) bool {
	w := d.Watch()
	for at, sum := range seen {
		switch at.Name {
		case lookFile:
			_, _ = w.ReadFile(at.File)
		case lookDir:
			_, _ = w.ReadDir(at.File)
		case lookLink:
			_, _ = w.evalSymlinks(at.File)
		case lookLinked:
			w.IsLink(at.File)
		case lookModules:
			w.installed(at.File)
		case lookLock:
			_, _ = w.catalogLock(at.File)
		default:
			w.functions.Repeat(at)
		}
		if now, ok := w.seen.Load(at); !ok || now != sum {
			return false
		}
	}
	return true
}

// outcome describes the result of a look for its digest.
func outcome(err error, data []byte) func() [sha256.Size]byte {
	return func() [sha256.Size]byte {
		return sha256.Sum256(fmt.Appendf(nil, "%t %t\x00%s", err != nil, errors.Is(err, fs.ErrNotExist), data))
	}
}

// ExcerptDisk is for code without the files around it. What an absent file holds
// stays open.
func ExcerptDisk() *Disk {
	d := new(Disk)
	d.functions.Excerpt = true
	return d
}

func (d *Disk) ReadFile(path string) ([]byte, error) {
	b, err := once(&d.shared().files, path, func() ([]byte, error) { return os.ReadFile(path) })
	d.note(builtin.Look{Name: lookFile, File: path}, outcome(err, b))
	return b, err
}

// ReadDir lists a link to a file as that file, since Terraform reads it too.
func (d *Disk) ReadDir(path string) ([]os.DirEntry, error) {
	entries, err := once(&d.shared().dirs, path, func() ([]os.DirEntry, error) {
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
	d.note(builtin.Look{Name: lookDir, File: path}, func() [sha256.Size]byte {
		var names []byte
		for _, e := range entries {
			names = fmt.Appendf(names, "%q %v\n", e.Name(), e.Type())
		}
		return outcome(err, names)()
	})
	return entries, err
}

type syntaxTree struct {
	file        *hcl.File
	diagnostics hcl.Diagnostics
}

// parsed keeps a syntax tree for other roots that see the same file under the
// same name, such as the module that all examples call.
func (d *Disk) parsed(name string, src []byte, parse func() (*hcl.File, hcl.Diagnostics)) (*hcl.File, hcl.Diagnostics) {
	digest := sha256.Sum256(src)
	t, _ := once(&d.shared().syntax, name+"\x00"+string(digest[:]), func() (syntaxTree, error) {
		f, ds := parse()
		return syntaxTree{f, ds}, nil
	})
	return t.file, t.diagnostics
}

func (d *Disk) evalSymlinks(path string) (string, error) {
	target, err := once(&d.shared().links, path, func() (string, error) { return filepath.EvalSymlinks(path) })
	d.note(builtin.Look{Name: lookLink, File: path}, outcome(err, []byte(target)))
	return target, err
}

// IsLink reports whether a path itself is a symbolic link.
func (d *Disk) IsLink(path string) bool {
	info, err := os.Lstat(path)
	linked := err == nil && info.Mode()&os.ModeSymlink != 0
	d.note(builtin.Look{Name: lookLinked, File: path}, outcome(nil, fmt.Append(nil, linked)))
	return linked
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
