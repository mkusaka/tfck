package lsp

import (
	"context"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
)

type diagnosticSet struct {
	version *int // Closed documents have no LSP version.
	items   []object
}

type diagnosticPublication struct {
	static, shown map[string]diagnosticSet
}

func (w *workspace) diagnosticBuffer(name string) (buffer, bool) {
	if b, ok := w.open[name]; ok {
		return b, true
	}
	b, ok := w.linked[name]
	return b, ok && inWorkspace(w.folders, filePath(b.uri))
}

func (w *workspace) diagnosticSets(ctx context.Context, root string, ds []Diagnostic, related bool) map[string]diagnosticSet {
	sets := map[string]diagnosticSet{}
	for _, b := range w.open {
		sets[b.uri] = diagnosticSet{version: &b.version}
	}
	for _, di := range ds {
		if ctx.Err() != nil {
			return nil
		}
		if name, item := w.render(root, di, related); item != nil {
			p := w.external[name]
			if p == "" {
				p = filepath.Join(root, name)
			}
			uri := fileURI(p)
			var version *int
			if b, ok := w.diagnosticBuffer(name); ok {
				uri, version = b.uri, &b.version
			}
			set := sets[uri]
			set.version = version
			set.items = append(set.items, item)
			sets[uri] = set
		}
	}
	return sets
}

// LSP publications replace the entire set for a URI. Merge the contributions
// of each caller and of the module itself, but never mix document versions.
func (s *stream) combined(uri string) diagnosticSet {
	var out diagnosticSet
	for _, root := range slices.Sorted(maps.Keys(s.publications)) {
		set := s.publications[root].shown[uri]
		if set.version != nil && (out.version == nil || *set.version > *out.version) {
			out = diagnosticSet{version: set.version}
		}
		if !reflect.DeepEqual(out.version, set.version) {
			continue
		}
		prior := out.items
		for _, item := range set.items {
			if !slices.ContainsFunc(prior, func(other object) bool { return reflect.DeepEqual(other, item) }) {
				out.items = append(out.items, item)
			}
		}
	}
	return out
}

func (s *stream) writeDiagnostics(uri string, set diagnosticSet) {
	if s.err != nil {
		return
	}
	p := object{"uri": uri, "diagnostics": append([]object{}, set.items...)}
	if set.version != nil {
		p["version"] = *set.version
	}
	data, err := encodeMessage(object{"method": "textDocument/publishDiagnostics", "params": p})
	s.write(data, err)
}

func (s *stream) publish(ctx context.Context, root string, sets map[string]diagnosticSet, live bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil || ctx.Err() != nil {
		return
	}
	p := s.publications[root]
	if !live && reflect.DeepEqual(p.static, sets) {
		return // Saving an unchanged revision must not briefly clear live findings.
	}
	before := map[string]diagnosticSet{}
	for uri := range p.shown {
		before[uri] = s.combined(uri)
	}
	for uri := range sets {
		if _, ok := before[uri]; !ok {
			before[uri] = s.combined(uri)
		}
	}
	p.shown = sets
	if !live {
		p.static = sets
	}
	s.publications[root] = p
	for _, uri := range slices.Sorted(maps.Keys(before)) {
		if next := s.combined(uri); !reflect.DeepEqual(before[uri], next) {
			s.writeDiagnostics(uri, next)
		}
	}
}

func (s *stream) closeDiagnostics(root, uri string, last bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if last {
		p := s.publications[root]
		delete(s.publications, root)
		for target := range p.shown {
			if target != uri {
				s.writeDiagnostics(target, s.combined(target))
			}
		}
	}
	for _, p := range s.publications {
		delete(p.static, uri)
		delete(p.shown, uri)
	}
	s.writeDiagnostics(uri, diagnosticSet{})
}
