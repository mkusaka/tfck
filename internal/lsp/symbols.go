package lsp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	hjson "github.com/hashicorp/hcl/v2/json"
	"github.com/mkusaka/tfck/internal/pattern"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/mkusaka/tfck/internal/selector"
	"github.com/zclconf/go-cty/cty"
)

// The command line answers the same questions as the editor, for a selector
// instead of a cursor. Positions are 1-based and columns count code points, as
// in diagnostics.

type Place struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
}

func (p Place) String() string { return fmt.Sprintf("%s:%d:%d", p.File, p.Line, p.Column) }

// Symbol is a declaration or a nested block.
type Symbol struct {
	Address string `json:"address"`
	Kind    string `json:"kind"`
	Name    string `json:"name,omitempty"`
	Module  string `json:"module"` // The directory, relative to the searched one.
	Place
	EndLine    int     `json:"end_line"`
	Docs       string  `json:"docs,omitempty"` // The description, or the comment above.
	Type       string  `json:"type,omitempty"`
	Default    string  `json:"default,omitempty"`
	Value      string  `json:"value,omitempty"` // Of a local or an output.
	URL        string  `json:"url,omitempty"`   // Documentation of the provider type or registry module.
	References []Place `json:"references,omitempty"`
}

type blockNode struct {
	p         *project
	root, dir string
	file      string
	idx       *index
	block     *hcl.Block
	local     *hcl.Attribute // For an entry of a locals block.
	parent    *blockNode
	children  []*blockNode
	name      string
	key       string // The name in the index of a top-level declaration.
	at        int    // Where the name, or else the block, starts.
	end       int
}

// nodes lists the blocks of a module in source order.
func (p *project) nodes(root, dir string) (out []*blockNode) {
	m := p.module(dir)
	for _, file := range m.names {
		if !isConfig(file) {
			continue
		}
		idx := m.files[file]
		var body hcl.Body
		if strings.HasSuffix(file, ".json") {
			if f, _ := hjson.Parse([]byte(idx.text), file); f != nil {
				body = f.Body
			}
		} else if f, _ := hclsyntax.ParseConfig([]byte(idx.text), file, hcl.InitialPos); f != nil {
			body = f.Body
		}
		if body == nil {
			continue
		}
		add := func(b *hcl.Block, local *hcl.Attribute, parent *blockNode) *blockNode {
			n := &blockNode{p: p, root: root, dir: dir, file: file, idx: idx, block: b, local: local, parent: parent}
			n.place()
			out = append(out, n)
			return n
		}
		var nested func(*blockNode, *hclsyntax.Body)
		nested = func(parent *blockNode, body *hclsyntax.Body) {
			for _, b := range body.Blocks {
				child := add(b.AsHCLBlock(), nil, parent)
				parent.children = append(parent.children, child)
				nested(child, b.Body)
			}
		}
		var blocks hcl.Blocks
		if native, ok := body.(*hclsyntax.Body); ok {
			for _, b := range native.Blocks {
				i := slices.IndexFunc(headers.Blocks, func(h hcl.BlockHeaderSchema) bool { return h.Type == b.Type })
				if i < 0 || len(b.Labels) == len(headers.Blocks[i].LabelNames) {
					blocks = append(blocks, b.AsHCLBlock())
				}
			}
		} else if content, _, _ := body.PartialContent(&headers); content != nil {
			blocks = content.Blocks
			slices.SortStableFunc(blocks, func(a, b *hcl.Block) int { return a.DefRange.Start.Byte - b.DefRange.Start.Byte })
		}
		for _, b := range blocks {
			if b.Type == "locals" {
				attrs, _ := b.Body.JustAttributes()
				var entries []*hcl.Attribute
				for _, a := range attrs {
					entries = append(entries, a)
				}
				slices.SortFunc(entries, func(a, b *hcl.Attribute) int { return a.Range.Start.Byte - b.Range.Start.Byte })
				for _, a := range entries {
					add(b, a, nil)
				}
				continue
			}
			n := add(b, nil, nil)
			if native, ok := b.Body.(*hclsyntax.Body); ok {
				nested(n, native)
			}
		}
	}
	return out
}

func (n *blockNode) place() {
	if n.local != nil {
		n.name, n.key = n.local.Name, "local."+n.local.Name
		n.at, n.end = n.local.NameRange.Start.Byte, n.local.Range.End.Byte
		return
	}
	b := n.block
	n.at, n.end = b.DefRange.Start.Byte, b.DefRange.End.Byte
	if body, ok := b.Body.(*hclsyntax.Body); ok {
		n.end = body.SrcRange.End.Byte
		for _, a := range body.Attributes {
			// The range of a block on one line stops before the closing brace.
			if a.SrcRange.End.Byte >= n.end {
				n.end += strings.IndexByte(n.idx.text[n.end:], '}') + 1
			}
		}
		n.end -= len(n.idx.text[:n.end]) - len(strings.TrimRight(n.idx.text[:n.end], " \t\r\n"))
	}
	labels := b.Labels
	if n.parent != nil {
		if b.Type == "dynamic" && len(labels) == 1 {
			n.name = labels[0]
		}
		return
	}
	switch b.Type {
	case "variable":
		n.key = "var." + labels[0]
	case "output", "module":
		n.key = b.Type + "." + labels[0]
	case "resource":
		n.key = strings.Join(labels, ".")
	case "data", "ephemeral", "action":
		n.key = b.Type + "." + strings.Join(labels, ".")
	case "provider":
		n.key = "provider." + labels[0]
		if alias, ok := n.Field("alias"); ok {
			n.key += "." + alias
			n.name = alias
		}
	}
	if n.name == "" && len(labels) > 0 {
		n.name = labels[len(labels)-1]
	}
	for _, s := range n.idx.symbols {
		if s.decl && s.name == n.key && n.at <= s.start && s.start < n.end {
			n.at = s.start
			break
		}
	}
}

func (n *blockNode) kind() string {
	if n.local != nil {
		return "local"
	}
	return n.block.Type
}

// Is accepts the block type, and a resource type such as aws_instance. The
// content of a dynamic block also answers to the name of the block it makes.
func (n *blockNode) Is(kind string) bool {
	if n.kind() == kind {
		return true
	}
	if n.local != nil {
		return false
	}
	return n.parent == nil && (len(n.block.Labels) == 2 || n.block.Type == "provider") && n.block.Labels[0] == kind || n.parent != nil && n.block.Type == "dynamic" && n.name == kind
}

func (n *blockNode) Name() string { return n.name }

func (n *blockNode) Parent() selector.Node {
	if n.parent == nil {
		return nil
	}
	return n.parent
}

func (n *blockNode) Children() (out []selector.Node) {
	for _, c := range n.children {
		out = append(out, c)
	}
	return out
}

func (n *blockNode) address() string {
	if n.parent != nil {
		if n.block.Type == "dynamic" {
			return n.parent.address() + "." + n.name
		}
		return n.parent.address() + "." + n.block.Type
	}
	if n.key != "" {
		return n.key
	}
	return strings.Join(append([]string{n.block.Type}, n.block.Labels...), ".")
}

func relative(root, path string) string {
	if rel, err := filepath.Rel(root, path); err == nil {
		return filepath.ToSlash(rel)
	}
	return filepath.ToSlash(path)
}

func (n *blockNode) attributes() hcl.Attributes {
	if n.local != nil {
		return hcl.Attributes{"value": {Name: "value", Expr: n.local.Expr}}
	}
	attrs, _ := n.block.Body.JustAttributes()
	return attrs
}

func (n *blockNode) Field(path string) (string, bool) {
	switch path {
	case "@name":
		return n.name, n.name != ""
	case "@address":
		return n.address(), true
	case "@file":
		return relative(n.root, filepath.Join(n.dir, n.file)), true
	case "@module":
		return relative(n.root, n.dir), true
	case "@type":
		if n.parent == nil && n.local == nil && len(n.block.Labels) == 2 {
			return n.block.Labels[0], true
		}
		return "", false
	}
	steps := strings.Split(path, ".")
	if a := n.attributes()[steps[0]]; a != nil {
		e := a.Expr
		for _, step := range steps[1:] {
			pairs, ds := hcl.ExprMap(e)
			if ds.HasErrors() {
				return "", false
			}
			i := slices.IndexFunc(pairs, func(pair hcl.KeyValuePair) bool { key, ok := literal(pair.Key); return ok && key == step })
			if i < 0 {
				return "", false
			}
			e = pairs[i].Value
		}
		return n.text(e), true
	}
	if n.local == nil && n.parent != nil && n.block.Type == "dynamic" {
		for _, child := range n.children {
			if child.block.Type == "content" {
				return child.Field(path)
			}
		}
	}
	for _, child := range n.children {
		if len(steps) > 1 && child.Is(steps[0]) {
			if text, ok := child.Field(strings.Join(steps[1:], ".")); ok {
				return text, true
			}
		} else if len(steps) == 1 && child.Is(steps[0]) {
			return "", true
		}
	}
	return "", false
}

// text renders a constant as its value and anything else as it is written.
func (n *blockNode) text(e hcl.Expression) string {
	if len(e.Variables()) == 0 {
		if v, ds := e.Value(nil); !ds.HasErrors() && v.IsKnown() && !v.IsNull() && v.Type().IsPrimitiveType() {
			if v.Type() == cty.Number && v.IsKnown() && !v.IsNull() && v.AsBigFloat().Sign() == 0 {
				v = cty.Zero // Not -0.
			}
			if s, err := provider.Text(v); err == nil {
				return s.AsString()
			}
		}
	}
	r := e.Range()
	if r.Start.Byte < 0 || r.End.Byte > len(n.idx.text) || r.Start.Byte > r.End.Byte {
		return ""
	}
	return n.idx.text[r.Start.Byte:r.End.Byte]
}

func (n *blockNode) Unused() bool { return n.key != "" && n.p.unused()[n.dir][n.key].dead }

func place(root, path, text string, offset int) Place {
	before := text[:offset]
	line := strings.Count(before, "\n") + 1
	return Place{relative(root, path), line, utf8.RuneCountInString(before[strings.LastIndexByte(before, '\n')+1:]) + 1}
}

func (n *blockNode) docs() string {
	if text, ok := n.Field("description"); ok && n.local == nil && n.parent == nil {
		return strings.TrimSpace(text)
	}
	start := n.at
	if n.local == nil {
		start = n.block.DefRange.Start.Byte
	}
	lines := strings.Split(n.idx.text[:strings.LastIndexByte(n.idx.text[:start], '\n')+1], "\n")
	var out []string
	for i := len(lines) - 2; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		text, ok := strings.CutPrefix(line, "#")
		if !ok {
			if text, ok = strings.CutPrefix(line, "//"); !ok {
				break
			}
		}
		out = append(out, strings.TrimSpace(text))
	}
	slices.Reverse(out)
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// url leads to the documentation in the public registry.
func (n *blockNode) url() string {
	if n.parent != nil || n.local != nil {
		return ""
	}
	if n.block.Type == "module" {
		for _, link := range n.p.links(n.dir, n.file) {
			if text, _ := link["target"].(string); strings.HasPrefix(text, "https://") && n.idx.within(link["range"].(span), n) {
				return text
			}
		}
		return ""
	}
	section := map[string]string{"resource": "resources", "data": "data-sources", "ephemeral": "ephemeral-resources", "action": "actions"}[n.block.Type]
	if section == "" {
		return ""
	}
	typ := n.block.Labels[0]
	local, rest, ok := strings.Cut(typ, "_")
	if explicit, set := n.Field("provider"); set {
		local, _, _ = strings.Cut(explicit, ".")
	}
	if !ok || local == "terraform" {
		return ""
	}
	source := "hashicorp/" + local
	m := n.p.module(n.dir)
	for _, file := range m.names {
		if declared := m.files[file].providerSource(file, local); declared != "" {
			source = declared
		}
	}
	source = strings.TrimPrefix(source, "registry.terraform.io/")
	if strings.Count(source, "/") != 1 {
		return ""
	}
	return "https://registry.terraform.io/providers/" + source + "/latest/docs/" + section + "/" + rest
}

func (idx *index) within(r span, n *blockNode) bool {
	start, ok := idx.offset(r.Start, true)
	return ok && n.block.DefRange.Start.Byte <= start && start < n.end
}

// providerSource reads required_providers of native configuration.
func (idx *index) providerSource(file, local string) string {
	if !strings.HasSuffix(file, ".tf") || !strings.Contains(idx.text, "required_providers") {
		return ""
	}
	f, _ := hclsyntax.ParseConfig([]byte(idx.text), file, hcl.InitialPos)
	if f == nil {
		return ""
	}
	for _, b := range f.Body.(*hclsyntax.Body).Blocks {
		if b.Type != "terraform" {
			continue
		}
		for _, inner := range b.Body.Blocks {
			a := inner.Body.Attributes[local]
			if inner.Type != "required_providers" || a == nil {
				continue
			}
			pairs, _ := hcl.ExprMap(a.Expr)
			for _, pair := range pairs {
				if key, _ := literal(pair.Key); key == "source" {
					source, _ := literal(pair.Value)
					return source
				}
			}
		}
	}
	return ""
}

func (n *blockNode) symbol() Symbol {
	path := filepath.Join(n.dir, n.file)
	out := Symbol{Address: n.address(), Kind: n.kind(), Name: n.name, Module: relative(n.root, n.dir), Place: place(n.root, path, n.idx.text, n.at),
		EndLine: strings.Count(n.idx.text[:n.end], "\n") + 1, Docs: n.docs(), URL: n.url()}
	sensitive, _ := n.Field("sensitive")
	switch {
	case n.local != nil:
		out.Value = n.text(n.local.Expr)
	case n.parent != nil:
	case out.Kind == "variable":
		out.Type, _ = n.Field("type")
		if a := n.attributes()["default"]; a != nil && sensitive != "true" {
			r := a.Expr.Range()
			if r.End.Byte <= len(n.idx.text) {
				out.Default = n.idx.text[r.Start.Byte:r.End.Byte] // With quotes, unlike a value.
			}
		}
	case out.Kind == "output" && sensitive != "true":
		out.Value, _ = n.Field("value")
	}
	if n.key != "" {
		for _, o := range n.p.occurrences(n.dir, n.key, true) {
			if !o.decl {
				out.References = append(out.References, place(n.root, o.path, o.idx.text, o.at.start))
			}
		}
	}
	return out
}

// A Workspace answers the command line from the files on disk.
type Workspace struct {
	p    *project
	base string // Displayed paths are relative to it.
}

// OpenWorkspace takes the directories with configuration. Of those, the ones
// in search are searched, for code in files that within accepts.
func OpenWorkspace(ctx context.Context, base string, dirs, search []string, within func(string) bool) *Workspace {
	p := projects{}.project(ctx, nil)
	p.dirs, p.scan, p.within = dirs, search, within
	return &Workspace{p, base}
}

// A Query selects code by a pattern, by a selector, or by a position in a file
// such as a diagnostic or an editor reports.
type Query struct {
	All          bool // Every declaration.
	Pattern      *pattern.Pattern
	Selector     selector.Selector
	File         string
	Line, Column int
}

var filePosition = regexp.MustCompile(`^(.+\.(?:tf|tfvars|tftest\.hcl|tf\.json|tfvars\.json)):([0-9]+)(?::([0-9]+))?$`)

// ParsePosition reads FILE:LINE[:COLUMN].
func ParsePosition(text string) (Query, bool) {
	m := filePosition.FindStringSubmatch(text)
	if m == nil {
		return Query{}, false
	}
	q := Query{File: m[1], Column: 1}
	q.Line, _ = strconv.Atoi(m[2])
	if m[3] != "" {
		q.Column, _ = strconv.Atoi(m[3])
	}
	return q, q.Line > 0 && q.Column > 0
}

// at follows the name at a position to its declaration. Elsewhere it returns
// the innermost block.
func (p *project) at(root string, q Query) *blockNode {
	path, err := filepath.Abs(q.File)
	if err != nil {
		return nil
	}
	dir := filepath.Dir(path)
	for range 3 { // Variable files and tests belong to a module above them.
		m := p.module(dir)
		name, err := filepath.Rel(dir, path)
		idx := m.files[name]
		if err != nil || idx == nil || !slices.ContainsFunc(m.names, isConfig) {
			dir = filepath.Dir(dir)
			continue
		}
		lines := strings.SplitAfter(idx.text, "\n")
		if q.Line < 1 || q.Line > len(lines) {
			return nil
		}
		offset := len(strings.Join(lines[:q.Line-1], ""))
		line := strings.TrimRight(lines[q.Line-1], "\r\n")
		if q.Column == 1 {
			offset += len(line) - len(strings.TrimLeft(line, " \t"))
		} else {
			end := offset + len(line)
			for range q.Column - 1 {
				_, size := utf8.DecodeRuneInString(idx.text[offset:end])
				if size == 0 {
					break // The end of the line.
				}
				offset += size
			}
		}
		offset = min(offset, len(idx.text))
		if t := p.target(dir, name, idx.towardsName(offset)); t.name != "" {
			for _, n := range p.nodes(root, t.dir) {
				if n.key == t.name {
					return n
				}
			}
			return nil
		}
		var best *blockNode
		for _, n := range p.nodes(root, dir) {
			start := n.at
			if n.local == nil {
				start = n.block.DefRange.Start.Byte
			}
			if n.file == name && start <= offset && offset <= n.end {
				best = n // Inner blocks come later.
			}
		}
		return best
	}
	return nil
}

func (p *project) find(root string, query Query) (out []*blockNode) {
	if query.File != "" {
		if n := p.at(root, query); n != nil {
			return []*blockNode{n}
		}
		return nil
	}
	for _, dir := range p.scan {
		for _, n := range p.nodes(root, dir) {
			if p.ctx.Err() == nil && p.within(filepath.Join(dir, n.file)) && (query.All && n.key != "" || !query.All && query.Selector.Match(n)) {
				out = append(out, n)
			}
		}
	}
	return out
}

// An Edit replaces text in a file.
type Edit struct {
	Place
	Old string `json:"old"`
	New string `json:"new"`

	path       string
	start, end int
}

// Changes are edits that belong together, and paths to rename after them.
type Changes struct {
	Edits []Edit `json:"edits"`
	From  string `json:"from,omitempty"`
	To    string `json:"to,omitempty"`
	// Skipped matches hold more than the pattern mentions.
	Skipped []Place `json:"skipped,omitempty"`
	root    string
}

func (p *project) changes(root string, workspaceEdit any) Changes {
	out := Changes{Edits: []Edit{}, root: root}
	edit, ok := workspaceEdit.(object)
	if !ok {
		return out
	}
	files, _ := edit["changes"].(map[string][]object) // Absent if nothing refers to a moved path.
	for uri, edits := range files {
		path := localURIPath(uri)
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		doc := newDocument(string(b))
		for _, e := range edits {
			r := e["range"].(span)
			start, _ := doc.offset(r.Start, true)
			end, _ := doc.offset(r.End, true)
			out.Edits = append(out.Edits, Edit{place(root, path, doc.text, start), doc.text[start:end], e["newText"].(string), path, start, end})
		}
	}
	sortEdits(out.Edits)
	return out
}

func sortEdits(edits []Edit) {
	slices.SortStableFunc(edits, func(a, b Edit) int {
		if c := strings.Compare(a.path, b.path); c != 0 {
			return c
		}
		return a.start - b.start
	})
}

// apply makes sorted edits to the text of one file.
func apply(text string, edits []Edit) (string, error) {
	var out strings.Builder
	last := 0
	for _, e := range edits {
		if e.start < last || e.end > len(text) || text[e.start:e.end] != e.Old {
			return "", errors.New(e.File + " changed in the meantime")
		}
		out.WriteString(text[last:e.start] + e.New)
		last = e.end
	}
	return out.String() + text[last:], nil
}

// Move prepares a rename of a file or directory with the paths that refer
// to it.
func (w *Workspace) Move(from, to string) (Changes, error) {
	p, root := w.p, w.base
	if _, err := os.Stat(from); err != nil {
		return Changes{}, errors.New("the path to move does not exist")
	}
	if _, err := os.Lstat(to); err == nil {
		return Changes{}, errors.New("the new path already exists")
	}
	out := p.changes(root, p.renameFiles([]fileChange{{OldURI: fileURI(from), NewURI: fileURI(to)}}))
	out.From, out.To = relative(root, from), relative(root, to)
	return out, p.ctx.Err()
}

// Write applies the edits and then the rename.
func (c Changes) Write() error {
	for i := 0; i < len(c.Edits); {
		path := c.Edits[i].path
		info, err := os.Stat(path)
		if err != nil {
			return errors.New("cannot read " + c.Edits[i].File)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return errors.New("cannot read " + c.Edits[i].File)
		}
		first := i
		for i < len(c.Edits) && c.Edits[i].path == path {
			i++
		}
		text, err := apply(string(b), c.Edits[first:i])
		if err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(text), info.Mode().Perm()); err != nil {
			return errors.New("cannot write " + relative(c.root, path))
		}
	}
	if c.From == "" {
		return nil
	}
	to := filepath.Join(c.root, filepath.FromSlash(c.To))
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return errors.New("cannot create the new directory")
	}
	if os.Rename(filepath.Join(c.root, filepath.FromSlash(c.From)), to) != nil {
		return errors.New("cannot move " + c.From)
	}
	return nil
}
