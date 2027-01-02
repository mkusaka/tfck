package lsp

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
)

var patterns = []string{"**/*.tf", "**/*.tf.json", "**/*.tfvars", "**/*.tfvars.json", "**/.terraform.lock.hcl", "**/.tfck.hcl"}

func fileOperations() object {
	filters := make([]object, 0, len(patterns))
	for _, glob := range patterns {
		filters = append(filters, object{"scheme": "file", "pattern": object{"glob": glob, "matches": "file"}})
	}
	opts := object{"filters": filters}
	// Renaming a directory, or a file that a function reads, affects paths.
	anything := object{"filters": []object{{"scheme": "file", "pattern": object{"glob": "**"}}}}
	return object{
		"fileOperations":   object{"didCreate": opts, "didRename": anything, "didDelete": opts, "willRename": anything},
		"workspaceFolders": object{"supported": true, "changeNotifications": true},
	}
}

// changesRules reports a change to a rules file, which applies to any module below it.
func (p params) changesRules() bool {
	rules := func(uri string) bool { return filepath.Base(localURIPath(uri)) == ".tfck.hcl" }
	return slices.ContainsFunc(p.Changes, func(c struct{ URI string }) bool { return rules(c.URI) }) ||
		slices.ContainsFunc(p.Files, func(f fileChange) bool { return rules(f.URI) || rules(f.OldURI) || rules(f.NewURI) })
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
	revision := workspace{docs: maps.Clone(w.docs), open: maps.Clone(w.open), linked: map[string]buffer{}, rootDir: resolvedDir(root)}
	for dir, child := range all {
		if root == dir {
			continue
		}
		rel, err := filepath.Rel(revision.rootDir, resolvedDir(dir))
		if err != nil || rel == "." {
			continue
		}
		for name := range child.open {
			if isConfig(name) {
				key := filepath.ToSlash(filepath.Join(rel, name))
				revision.docs[key] = child.docs[name]
				revision.linked[key] = child.open[name]
			}
		}
	}
	return revision
}

func (all projects) affected(dirs map[string]bool) map[string]*workspace {
	out := map[string]*workspace{}
	for dir, config := range dirs {
		if config {
			// Local sources can point to any relative directory, including
			// modules that were missing on the last pass.
			return all
		}
		if w := all[dir]; w != nil {
			out[dir] = w
		}
	}
	return out
}

func resolvedDir(dir string) string {
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		return resolved
	} else if parent := filepath.Dir(dir); os.IsNotExist(err) && parent != dir {
		return filepath.Join(resolvedDir(parent), filepath.Base(dir))
	}
	return dir
}

func (w *workspace) externalPath(name string) string {
	if p, ok := w.external[name]; ok {
		return p
	}
	if w.external == nil {
		w.external = map[string]string{}
	}
	whenResolved := filepath.Join(w.rootDir, name)
	for _, folder := range w.folders {
		if rel, err := filepath.Rel(resolvedDir(folder), whenResolved); err == nil && filepath.IsLocal(rel) {
			w.external[name] = filepath.Join(folder, rel)
			return w.external[name]
		}
	}
	w.external[name] = ""
	return ""
}

func inWorkspace(folders []string, path string) bool {
	return slices.ContainsFunc(folders, func(folder string) bool {
		rel, err := filepath.Rel(folder, path)
		return err == nil && filepath.IsLocal(rel)
	})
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
	s.closeDiagnostics(dir, b.uri, len(w.open) == 0)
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
			dir := filepath.Dir(path)
			dirs[dir] = dirs[dir] || isConfig(path)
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
			if path := localURIPath(f.NewURI); path != "" && filePath(f.NewURI) == "" {
				if info, err := os.Stat(path); err == nil && info.IsDir() {
					dirs[path] = true // Every module may have called it.
				}
			}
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
