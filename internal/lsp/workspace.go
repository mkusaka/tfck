package lsp

import (
	"maps"
	"path/filepath"
)

var patterns = []string{"**/*.tf", "**/*.tf.json", "**/*.tfvars", "**/*.tfvars.json", "**/.terraform.lock.hcl"}

func fileOperations() object {
	var filters []object
	for _, glob := range patterns {
		filters = append(filters, object{"scheme": "file", "pattern": object{"glob": glob, "matches": "file"}})
	}
	opts := object{"filters": filters}
	return object{"fileOperations": object{"didCreate": opts, "didRename": opts, "didDelete": opts}}
}

type projects map[string]*workspace

func (all projects) get(dir string) *workspace {
	if all[dir] == nil {
		all[dir] = &workspace{docs: map[string]*document{}, open: map[string]buffer{}}
	}
	return all[dir]
}

// Child configurations can affect diagnostics of a parent call. Keep them
// out of the parent symbol namespace and never inherit child input values.
func (all projects) overlay(root string) workspace {
	w := all[root]
	revision := workspace{docs: maps.Clone(w.docs), open: maps.Clone(w.open)}
	for dir, child := range all {
		if root == dir {
			continue
		}
		rel, err := filepath.Rel(root, dir)
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		for name := range child.open {
			if isConfig(name) {
				revision.docs[filepath.Join(rel, name)] = child.docs[name]
			}
		}
	}
	return revision
}

func (all projects) affected(dirs map[string]bool) map[string]*workspace {
	out := map[string]*workspace{}
	for dir := range dirs {
		for {
			if w := all[dir]; w != nil {
				out[dir] = w
			}
			next := filepath.Dir(dir)
			if dir == next {
				break
			}
			dir = next
		}
	}
	return out
}

func (all projects) closeFile(s *stream, path string) (*document, buffer) {
	dir, name := filepath.Dir(path), filepath.Base(path)
	w := all[dir]
	if w == nil || w.open[name].uri == "" {
		return nil, buffer{}
	}
	if w.cancel != nil {
		w.cancel()
	}
	b := w.open[name]
	d := w.docs[name]
	delete(w.open, name)
	delete(w.docs, name)
	if s.history != nil {
		s.mu.Lock()
		delete(s.history, b.uri)
		s.mu.Unlock()
	}
	s.send(object{"method": "textDocument/publishDiagnostics", "params": object{"uri": b.uri, "diagnostics": []object{}}})
	if len(w.open) == 0 {
		delete(all, dir)
	}
	return d, b
}

type fileChange struct{ URI, OldURI, NewURI string }

// Watch notifications describe the disk only. Explicit file operations
// also move or retire unsaved buffers. A later didClose is idempotent.
func (all projects) fileChanges(s *stream, method string, p params) map[string]bool {
	dirs := map[string]bool{}
	mark := func(uri string) string {
		path := filePath(uri)
		if path != "" {
			dirs[filepath.Dir(path)] = true
		}
		return path
	}
	for _, c := range p.Changes {
		mark(c.URI)
	}
	// Detach every source before attaching any destination. A single
	// operation may exchange two files, or reuse a path in a rename chain.
	type move struct {
		path   string
		buffer buffer
		doc    *document
	}
	var moves []move
	for _, f := range p.Files {
		switch method {
		case "workspace/didRenameFiles":
			old, next := mark(f.OldURI), mark(f.NewURI)
			if old == "" || old == next {
				continue
			}
			d, b := all.closeFile(s, old)
			if d != nil && next != "" {
				b.uri = f.NewURI
				moves = append(moves, move{next, b, d})
			}
		case "workspace/didDeleteFiles":
			if path := mark(f.URI); path != "" {
				all.closeFile(s, path)
			}
		case "workspace/didCreateFiles":
			mark(f.URI)
		}
	}
	for _, m := range moves {
		name := filepath.Base(m.path)
		w := all.get(filepath.Dir(m.path))
		if w.open[name].uri == "" {
			w.docs[name], w.open[name] = m.doc, m.buffer
		}
	}
	return dirs
}
