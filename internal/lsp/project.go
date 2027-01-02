package lsp

import (
	"context"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

const maxProjectEntries = 200_000

// A project is one immutable view of the workspace folders for a request that
// crosses files: open buffers first, then the disk. Modules load on demand.
type project struct {
	ctx     context.Context
	folders []string
	open    map[string]map[string]*document // By directory and file name.
	uris    map[string]string               // Of open buffers, by path.
	modules map[string]*module
	dirs    []string

	// For the command line.
	scan   []string
	within func(string) bool
	idle   map[string]map[string]idleness
}

func (all projects) project(ctx context.Context, folders []string) *project {
	p := &project{ctx: ctx, folders: folders, open: map[string]map[string]*document{}, uris: map[string]string{}, modules: map[string]*module{}}
	for dir, w := range all {
		p.open[dir] = map[string]*document{}
		for name, b := range w.open {
			p.open[dir][name] = w.docs[name]
			p.uris[filepath.Join(dir, name)] = b.uri
		}
	}
	return p
}

func (p *project) uri(path string) string {
	if uri := p.uris[path]; uri != "" {
		return uri
	}
	return fileURI(path)
}

// module indexes the configuration of a directory with the variable files and
// tests that belong to it.
func (p *project) module(dir string) *module {
	if m := p.modules[dir]; m != nil {
		return m
	}
	all := &symbols{files: map[string]*index{}}
	add := func(name string) {
		doc := p.open[filepath.Join(dir, filepath.Dir(name))][filepath.Base(name)]
		if doc == nil {
			b, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				return
			}
			doc = newDocument(string(b))
		}
		idx := parse(name, doc)
		all.files[name] = idx
		all.names = append(all.names, name)
		if idx.override {
			all.overrides = append(all.overrides, idx)
		}
	}
	list := func(sub string) (config bool, names, dirs []string) {
		seen := map[string]bool{}
		visit := func(name string) {
			if !seen[name] && !strings.HasPrefix(name, ".") && (isConfig(name) || IsInput(name) || isTest(name)) {
				seen[name] = true
				config = config || isConfig(name)
				names = append(names, name)
			}
		}
		entries, _ := os.ReadDir(filepath.Join(dir, sub))
		for _, e := range entries {
			if e.IsDir() {
				dirs = append(dirs, e.Name())
			} else {
				visit(e.Name())
			}
		}
		for name := range p.open[filepath.Join(dir, sub)] {
			visit(name)
		}
		slices.Sort(names)
		return config, names, dirs
	}
	_, names, dirs := list(".")
	for _, name := range names {
		add(name)
	}
	// Directories such as envs, tests or tests/unit belong to this module
	// unless they have configuration of their own.
	var below func(dirs []string, parent string, depth int)
	below = func(dirs []string, parent string, depth int) {
		for _, name := range dirs {
			if strings.HasPrefix(name, ".") || name == "node_modules" {
				continue
			}
			sub := filepath.Join(parent, name)
			config, names, inner := list(sub)
			if config {
				continue
			}
			for _, name := range names {
				add(filepath.Join(sub, name))
			}
			if depth > 1 {
				below(inner, sub, depth-1)
			}
		}
	}
	below(dirs, "", 2)
	// An override file can have the source of a call, or another one.
	sources := map[string]string{}
	for _, override := range []bool{false, true} {
		for _, name := range all.names {
			for _, c := range all.files[name].calls {
				if all.files[name].override == override && c.source != "" {
					sources[c.name] = c.source
				}
			}
		}
	}
	for _, idx := range all.files {
		for i := range idx.calls {
			idx.calls[i].from = sources[idx.calls[i].name]
		}
	}
	m := &module{symbols: all, ctx: p.ctx, values: map[string]cty.Value{}}
	p.modules[dir] = m
	return m
}

// directories lists those with configuration below the workspace folders.
func (p *project) directories() []string {
	if p.dirs != nil {
		return p.dirs
	}
	seen := map[string]bool{}
	budget := maxProjectEntries
	for _, folder := range p.folders {
		_ = filepath.WalkDir(folder, func(path string, e fs.DirEntry, err error) error {
			if budget--; budget < 0 || p.ctx.Err() != nil {
				return filepath.SkipAll
			}
			switch {
			case err != nil:
				return nil
			case e.IsDir() && path != folder && (strings.HasPrefix(e.Name(), ".") || e.Name() == "node_modules"):
				return filepath.SkipDir
			case !e.IsDir() && isConfig(e.Name()):
				seen[filepath.Dir(path)] = true
			}
			return nil
		})
	}
	for dir := range p.open {
		seen[dir] = true
	}
	p.dirs = []string{}
	for dir := range seen {
		p.dirs = append(p.dirs, dir)
	}
	slices.Sort(p.dirs)
	return p.dirs
}

// callee returns the directory of a local module.
func callee(dir string, c moduleCall) string {
	if c.source = c.from; !c.local() {
		return ""
	}
	return filepath.Join(dir, filepath.FromSlash(c.source))
}

// target is a declaration in a module, or a file.
type target struct {
	dir, name string
	at        extentRange // Where the request points.
	path      string
}

func (p *project) target(dir, name string, pos int) target {
	m := p.module(dir)
	idx := m.files[name]
	if idx == nil {
		return target{}
	}
	calls := map[string]moduleCall{}
	for _, n := range m.names {
		for _, c := range m.files[n].calls {
			calls[c.name] = c
		}
	}
	for _, c := range idx.calls {
		child := callee(dir, c)
		if child == "" {
			continue
		}
		if c.source != "" && c.at.contains(pos) {
			return target{path: child, at: c.at}
		}
		for _, a := range c.arguments {
			if at := (extentRange{a.start, a.end}); at.contains(pos) {
				return target{dir: child, name: "var." + a.name, at: at}
			}
		}
	}
	for _, o := range idx.outputs {
		if child := callee(dir, calls[o.call]); child != "" && o.at.contains(pos) {
			return target{dir: child, name: "output." + o.name, at: o.at}
		}
	}
	for _, f := range idx.paths {
		if f.at.contains(pos) {
			return target{path: filepath.Join(dir, filepath.FromSlash(f.path)), at: f.at}
		}
	}
	for _, s := range idx.symbols {
		if at := (extentRange{s.start, s.end}); at.contains(pos) {
			return target{dir: dir, name: s.name, at: at}
		}
	}
	return target{}
}

type occurrence struct {
	path string
	idx  *index
	at   extentRange
	decl bool
	// state marks an address in a moved or removed block.
	state bool
}

// occurrences finds a declaration and everything that names it, including the
// calls of a module elsewhere in the workspace if asked for.
func (p *project) occurrences(dir, name string, callers bool) (out []occurrence) {
	m := p.module(dir)
	for _, n := range m.names {
		idx := m.files[n]
		for _, s := range idx.symbols {
			if s.name == name {
				state := slices.ContainsFunc(idx.state, func(r extentRange) bool { return r.contains(s.start) })
				out = append(out, occurrence{filepath.Join(dir, n), idx, extentRange{s.start, s.end}, s.decl, state})
			}
		}
	}
	input, isInput := strings.CutPrefix(name, "var.")
	output, isOutput := strings.CutPrefix(name, "output.")
	if !callers || !isInput && !isOutput {
		return out
	}
	want := resolvedDir(dir)
	for _, caller := range p.directories() {
		if p.ctx.Err() != nil {
			return nil
		}
		m := p.module(caller)
		calls := map[string]bool{}
		for _, n := range m.names {
			for _, c := range m.files[n].calls {
				if child := callee(caller, c); child == "" || child != dir && resolvedDir(child) != want {
					continue
				}
				calls[c.name] = true
				for _, a := range c.arguments {
					if isInput && a.name == input {
						out = append(out, occurrence{path: filepath.Join(caller, n), idx: m.files[n], at: extentRange{a.start, a.end}})
					}
				}
			}
		}
		for _, n := range m.names {
			for _, o := range m.files[n].outputs {
				if isOutput && calls[o.call] && o.name == output {
					out = append(out, occurrence{path: filepath.Join(caller, n), idx: m.files[n], at: o.at})
				}
			}
		}
	}
	return out
}

func (p *project) location(path string, idx *index, at extentRange) object {
	return object{"uri": p.uri(path), "range": idx.extent(at.start, at.end)}
}

// opened returns where to go for a file, or for a module directory.
func (p *project) opened(path string) []object {
	info, err := os.Stat(path)
	if err != nil {
		return []object{}
	}
	if info.IsDir() {
		m := p.module(path)
		i := slices.Index(m.names, "main.tf")
		if i < 0 {
			i = slices.IndexFunc(m.names, isConfig)
		}
		if i < 0 {
			return []object{}
		}
		path = filepath.Join(path, m.names[i])
	}
	return []object{{"uri": p.uri(path), "range": span{}}}
}

func (p *project) navigate(method, dir, name string, q params) (any, int) {
	m := p.module(dir)
	idx := m.files[name]
	if idx == nil {
		return nil, 0
	}
	pos, ok := idx.offset(q.Position, true)
	if !ok {
		return nil, -32602
	}
	if method == "textDocument/definition" || method == "textDocument/references" {
		pos = idx.towardsName(pos)
	}
	t := p.target(dir, name, pos)
	if t.name == "" && t.path == "" {
		if at, ok := idx.instance(pos); ok && method == "textDocument/definition" {
			return []object{p.location(filepath.Join(dir, name), idx, at)}, 0
		}
		return nil, 0
	}
	if t.path != "" {
		if method == "textDocument/definition" {
			return p.opened(t.path), 0
		}
		return nil, 0
	}
	owner := p.module(t.dir)
	if _, ok := owner.lookup(t.name); !ok {
		return nil, 0
	}
	switch method {
	case "textDocument/definition", "textDocument/references", "textDocument/documentHighlight":
		locations := []object{}
		for _, o := range p.occurrences(t.dir, t.name, method == "textDocument/references" || t.dir != dir) {
			switch {
			case method == "textDocument/definition" && !o.decl, method == "textDocument/references" && o.decl && !q.Context.IncludeDeclaration:
			case method != "textDocument/documentHighlight":
				locations = append(locations, p.location(o.path, o.idx, o.at))
			case o.path == filepath.Join(dir, name):
				locations = append(locations, object{"range": o.idx.extent(o.at.start, o.at.end)})
			}
		}
		return locations, 0
	}
	// The declaration of a default provider is its type, not a name.
	if strings.Count(t.name, ".") == 1 && strings.HasPrefix(t.name, "provider.") || slices.Contains(strings.Split(filepath.ToSlash(t.dir), "/"), ".terraform") {
		return nil, 0
	}
	if method == "textDocument/prepareRename" {
		return idx.extent(t.at.start, t.at.end), 0
	}
	next := t.name[:strings.LastIndexByte(t.name, '.')+1] + q.NewName
	if _, exists := owner.lookup(next); !utf8.ValidString(q.NewName) || !hclsyntax.ValidIdentifier(q.NewName) || exists && next != t.name {
		return nil, -32602
	}
	edits := map[string][]object{}
	stateful := !strings.HasPrefix(t.name, "var.") && !strings.HasPrefix(t.name, "local.") && !strings.HasPrefix(t.name, "output.") &&
		!strings.HasPrefix(t.name, "data.") && !strings.HasPrefix(t.name, "ephemeral.") && !strings.HasPrefix(t.name, "action.") && !strings.HasPrefix(t.name, "provider.")
	moved := false
	for _, o := range p.occurrences(t.dir, t.name, true) {
		if stateful && o.state {
			continue // An earlier move ends at the old address, where the new one starts.
		}
		uri := p.uri(o.path)
		edits[uri] = append(edits[uri], object{"range": o.idx.extent(o.at.start, o.at.end), "newText": q.NewName})
		if o.decl && stateful && next != t.name && !o.idx.override && !moved {
			moved = true
			// Without this block the next plan destroys the object.
			if !strings.HasSuffix(o.path, ".tf") {
				return nil, -32803 // A JSON file has no place to add one.
			}
			text := "\nmoved {\n  from = " + t.name + "\n  to   = " + next + "\n}\n"
			if !strings.HasSuffix(o.idx.text, "\n") {
				text = "\n" + text
			}
			end := len(o.idx.text)
			edits[uri] = append(edits[uri], object{"range": o.idx.extent(end, end), "newText": text})
		}
	}
	return object{"changes": edits}, 0
}

// towardsName moves from the start of an address, such as var in var.size, to
// the name that it leads to.
func (idx *index) towardsName(pos int) int {
	end := pos + len(idx.text[pos:]) - len(strings.TrimLeftFunc(idx.text[pos:], func(r rune) bool { return !separator(r) }))
	for _, s := range idx.symbols {
		if s.start <= pos && pos <= s.end {
			return pos
		}
		if pos < s.start && s.end <= end {
			return s.start
		}
	}
	return pos
}

// instance leads from each and count to the argument that defines them.
func (idx *index) instance(pos int) (extentRange, bool) {
	word := idx.text[len(strings.TrimRightFunc(idx.text[:pos], func(r rune) bool { return !separator(r) })):]
	scopes := idx.scopes
	switch {
	case strings.HasPrefix(word, "count."):
		scopes = idx.counts
	case !strings.HasPrefix(word, "each."):
		return extentRange{}, false
	}
	for _, s := range scopes {
		if s.start <= pos && pos <= s.end {
			return extentRange{s.arg.Range.Start.Byte, s.arg.Range.End.Byte}, true
		}
	}
	return extentRange{}, false
}

// renameFiles updates the module sources and file paths that a rename of
// files or directories would break. The edits apply before the rename.
func (p *project) renameFiles(files []fileChange) object {
	type move struct{ from, to string }
	var moves []move
	for _, f := range files {
		if from, to := localURIPath(f.OldURI), localURIPath(f.NewURI); from != "" && to != "" {
			moves = append(moves, move{from, to})
		}
	}
	moved := func(path string) string {
		best := ""
		out := path
		for _, m := range moves {
			if rest, ok := strings.CutPrefix(path+string(filepath.Separator), m.from+string(filepath.Separator)); ok && len(m.from) > len(best) {
				best, out = m.from, filepath.Join(m.to, rest)
			}
		}
		return out
	}
	edits := map[string][]object{}
	for _, dir := range p.directories() {
		if p.ctx.Err() != nil {
			return nil
		}
		m := p.module(dir)
		for _, n := range m.names {
			idx, path := m.files[n], filepath.Join(dir, n)
			newDir := filepath.Dir(moved(path))
			if isTest(n) {
				newDir = moved(dir) // Paths in a test start at the tested module.
			}
			replace := func(target string, at extentRange, prefix string) {
				next := moved(target)
				if next == target && newDir == dir {
					return
				}
				rel, err := filepath.Rel(newDir, next)
				if err != nil {
					return
				}
				rel = filepath.ToSlash(rel)
				if !strings.HasPrefix(rel, "../") {
					rel = prefix + rel
				}
				if rel != idx.text[at.start:at.end] {
					edits[p.uri(path)] = append(edits[p.uri(path)], object{"range": idx.extent(at.start, at.end), "newText": rel})
				}
			}
			for _, c := range idx.calls {
				// The source of a call can be in an override file instead.
				if child := callee(dir, c); child != "" && c.source != "" {
					replace(child, c.at, "./")
				}
			}
			for _, f := range idx.paths {
				replace(filepath.Join(dir, filepath.FromSlash(f.path)), f.at, "")
			}
		}
	}
	if len(edits) == 0 {
		return nil
	}
	return object{"changes": edits}
}

func symbolKind(name string) int {
	root, _, _ := strings.Cut(name, ".")
	switch root {
	case "var":
		return 13 // Variable
	case "local":
		return 14 // Constant
	case "output":
		return 7 // Property
	case "module", "provider":
		return 2 // Module
	}
	return 19 // Object
}

func (p *project) search(query string) []object {
	out := []object{}
	query = strings.ToLower(query)
	for _, dir := range p.directories() {
		m := p.module(dir)
		for _, n := range m.names {
			for _, s := range m.files[n].symbols {
				if s.decl && strings.Contains(strings.ToLower(s.name), query) {
					if len(out) == 500 || p.ctx.Err() != nil {
						return out
					}
					path := filepath.Join(dir, n)
					out = append(out, object{"name": s.name, "kind": symbolKind(s.name), "containerName": filepath.Base(dir), "location": p.location(path, m.files[n], extentRange{s.start, s.end})})
				}
			}
		}
	}
	return out
}

func (p *project) links(dir, name string) []object {
	out := []object{}
	idx := p.module(dir).files[name]
	if idx == nil {
		return out
	}
	add := func(at extentRange, uri string) {
		out = append(out, object{"range": idx.extent(at.start, at.end), "target": uri})
	}
	for _, c := range idx.calls {
		if child := callee(dir, c); child != "" {
			if to := p.opened(child); len(to) > 0 {
				add(c.at, to[0]["uri"].(string))
			}
		} else if parts := strings.Split(strings.Split(c.source, "//")[0], "/"); registryModule.MatchString(c.source) && len(parts) == 3 {
			page := "latest"
			if exactVersion.MatchString(c.version) {
				page = c.version
			}
			add(c.at, (&url.URL{Scheme: "https", Host: "registry.terraform.io", Path: "/modules/" + strings.Join(parts, "/") + "/" + page}).String())
		}
	}
	for _, f := range idx.paths {
		path := filepath.Join(dir, filepath.FromSlash(f.path))
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			add(f.at, fileURI(path))
		}
	}
	return out
}

var (
	registryModule = regexp.MustCompile(`^[A-Za-z0-9_-]+/[A-Za-z0-9_-]+/[a-z0-9-]+(?://.*)?$`)
	exactVersion   = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	outputPrefix   = regexp.MustCompile(`(?:^|[^A-Za-z0-9_.-])module\.([A-Za-z0-9_-]+)(?:\[[^\]\n]*\])?\.([A-Za-z0-9_-]*)$`)
)

// completeOutput lists the outputs of a local module after module.NAME.
func (p *project) completeOutput(dir, name string, q params) []object {
	m := p.module(dir)
	idx := m.files[name]
	if idx == nil {
		return nil
	}
	pos, ok := idx.offset(q.Position, true)
	if !ok {
		return nil
	}
	line := idx.text[strings.LastIndexByte(idx.text[:pos], '\n')+1 : pos]
	match := outputPrefix.FindStringSubmatch(line)
	if match == nil {
		return nil
	}
	for _, n := range m.names {
		for _, c := range m.files[n].calls {
			child := callee(dir, c)
			if c.name != match[1] || child == "" {
				continue
			}
			out := []object{}
			for address := range p.module(child).addresses {
				if output, ok := strings.CutPrefix(address, "output."); ok && strings.HasPrefix(output, match[2]) {
					out = append(out, object{"label": output, "kind": 10})
				}
			}
			slices.SortFunc(out, func(a, b object) int { return strings.Compare(a["label"].(string), b["label"].(string)) })
			return out
		}
	}
	return nil
}

// hover describes an input or output of a called module.
func (p *project) hover(dir, name string, q params) any {
	idx := p.module(dir).files[name]
	if idx == nil {
		return nil
	}
	pos, ok := idx.offset(q.Position, true)
	if !ok {
		return nil
	}
	t := p.target(dir, name, pos)
	if t.name == "" || t.dir == dir {
		return nil
	}
	m := p.module(t.dir)
	s, ok := m.lookup(t.name)
	if !ok {
		return nil
	}
	value := t.name
	if strings.HasPrefix(t.name, "var.") {
		value += " : " + m.describe(idx, pos, t.name).FriendlyName()
		if detail := m.metadata(t.name); detail != "" {
			value += "\n" + detail
		}
	}
	if a := s.attrs["description"]; a != nil {
		if text, ok := literal(a.Expr); ok {
			value += "\n" + strings.TrimSpace(text)
		}
	}
	return object{"range": idx.extent(t.at.start, t.at.end), "contents": object{"kind": "plaintext", "value": value}}
}
