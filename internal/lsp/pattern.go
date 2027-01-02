package lsp

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/pattern"
)

// The JSON form of a match is that of ast-grep: lines and columns start at 0
// here. In and Symbols are additions.

type point struct {
	Line   int `json:"line"`
	Column int `json:"column"`
}

type offsets struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

type matchRange struct {
	ByteOffset offsets `json:"byteOffset"`
	Start      point   `json:"start"`
	End        point   `json:"end"`
}

type captured struct {
	Text  string     `json:"text"`
	Range matchRange `json:"range"`
}

type metaVariables struct {
	Single      map[string]captured   `json:"single"`
	Multi       map[string][]captured `json:"multi"`
	Transformed map[string]string     `json:"transformed"`
}

// Hit is one result of a query.
type Hit struct {
	Text      string     `json:"text"`
	Range     matchRange `json:"range"`
	File      string     `json:"file"`
	Lines     string     `json:"lines"`
	CharCount struct {
		Leading  int `json:"leading"`
		Trailing int `json:"trailing"`
	} `json:"charCount"`
	Replacement   *string       `json:"replacement,omitempty"`
	Language      string        `json:"language"`
	MetaVariables metaVariables `json:"metaVariables"`
	In            string        `json:"in,omitempty"` // The block around a match that is no block itself.
	// Symbols are the declaration that matches, or else those that the code
	// refers to.
	Symbols []*Symbol `json:"symbols,omitempty"`
	// Declares tells that Symbols holds the match itself.
	Declares bool `json:"-"`
}

type hit struct {
	pattern.Match
	path, file string
	idx        *index
	node       *blockNode // The declaration or block itself.
	in         *blockNode
}

func isExpression(n hclsyntax.Node) bool {
	_, ok := n.(hclsyntax.Expression)
	return ok
}

func (n *blockNode) start() int {
	if n.local != nil {
		return n.at
	}
	return n.block.DefRange.Start.Byte
}

func (p *project) hits(root string, query Query) (out []hit) {
	if query.Pattern == nil {
		for _, n := range p.find(root, query) {
			m := pattern.Match{Start: n.start(), End: n.end}
			out = append(out, hit{Match: m, path: filepath.Join(n.dir, n.file), file: n.file, idx: n.idx, node: n})
		}
		return out
	}
	seen := map[string]bool{}
	for _, dir := range p.scan {
		m := p.module(dir)
		var nodes []*blockNode
		for _, name := range m.names {
			path := filepath.Join(dir, name)
			if p.ctx.Err() != nil || seen[path] || !p.within(path) || strings.HasSuffix(name, ".json") {
				continue
			}
			seen[path] = true
			idx := m.files[name]
			f, _ := hclsyntax.ParseConfig([]byte(idx.text), name, hcl.InitialPos)
			if f == nil {
				continue
			}
			found := query.Pattern.Find(f.Body.(*hclsyntax.Body), idx.text)
			if len(found) > 0 && nodes == nil {
				nodes = p.nodes(root, dir)
			}
			for _, m := range found {
				h := hit{Match: m, path: path, file: name, idx: idx}
				for _, n := range nodes {
					switch {
					case n.file != name:
					case n.start() == m.Start && !isExpression(m.Node):
						h.node = n
					case n.start() <= m.Start && m.End <= n.end:
						h.in = n // Inner blocks come later.
					}
				}
				out = append(out, h)
			}
		}
	}
	return out
}

func (h hit) expand(rewrite string) string {
	return h.Match.Expand(rewrite, h.idx.text)
}

func (h hit) edit(root string, start, end int, text string) Edit {
	return Edit{place(root, h.path, h.idx.text, start), h.idx.text[start:end], text, h.path, start, end}
}

func (h hit) result(root string) Hit {
	text := h.idx.text
	at := func(offset int) point {
		line := strings.LastIndexByte(text[:offset], '\n') + 1
		return point{strings.Count(text[:offset], "\n"), utf8.RuneCountInString(text[line:offset])}
	}
	capture := func(s pattern.Span) captured {
		return captured{text[s.Start:s.End], matchRange{offsets{s.Start, s.End}, at(s.Start), at(s.End)}}
	}
	whole := capture(h.Span)
	out := Hit{Text: whole.Text, Range: whole.Range, File: relative(root, h.path), Language: "Hcl",
		MetaVariables: metaVariables{map[string]captured{}, map[string][]captured{}, map[string]string{}}}
	first := strings.LastIndexByte(text[:h.Start], '\n') + 1
	last := len(text)
	if n := strings.IndexByte(text[h.End:], '\n'); n >= 0 {
		last = h.End + n
	}
	out.Lines = text[first:last]
	out.CharCount.Leading = utf8.RuneCountInString(text[first:h.Start])
	out.CharCount.Trailing = utf8.RuneCountInString(text[h.End:last])
	for name, s := range h.Single {
		out.MetaVariables.Single[name] = capture(s)
	}
	for name, spans := range h.Multi {
		all := make([]captured, 0, len(spans))
		for _, s := range spans {
			all = append(all, capture(s))
		}
		out.MetaVariables.Multi[name] = all
	}
	out.Declares = h.node != nil
	if h.node == nil && h.in != nil {
		out.In = h.in.address()
	}
	return out
}

// referred lists the declarations that the code of a match names, in the
// order of their first use. nodes is by directory.
func (p *project) referred(root string, h hit, nodes map[string][]*blockNode) (out []*blockNode) {
	if h.node != nil {
		return []*blockNode{h.node}
	}
	dir := strings.TrimSuffix(strings.TrimSuffix(h.path, filepath.FromSlash(h.file)), string(filepath.Separator))
	var at []int
	for _, s := range h.idx.symbols {
		at = append(at, s.start)
	}
	for _, o := range h.idx.outputs {
		at = append(at, o.at.start)
	}
	for _, c := range h.idx.calls {
		for _, a := range c.arguments {
			at = append(at, a.start)
		}
	}
	slices.Sort(at)
	for _, pos := range slices.Compact(at) {
		if pos < h.Start || pos >= h.End {
			continue
		}
		t := p.target(dir, h.file, pos)
		if t.name == "" {
			continue
		}
		if _, ok := nodes[t.dir]; !ok {
			nodes[t.dir] = p.nodes(root, t.dir)
		}
		i := slices.IndexFunc(nodes[t.dir], func(n *blockNode) bool { return n.key == t.name })
		if i >= 0 && !slices.Contains(out, nodes[t.dir][i]) {
			out = append(out, nodes[t.dir][i])
		}
	}
	return out
}

// A Selection is the code of a query, with the places that refer to the
// declarations in it.
type Selection struct {
	Hits  []Hit
	Dirs  []string // Of the hits.
	texts map[string]string
	spans map[string][]pattern.Span // By path.
}

// Select finds code, on request with what is known about the declarations.
func (w *Workspace) Select(query Query, info bool) (Selection, error) {
	p, root := w.p, w.base
	out := Selection{Hits: []Hit{}, texts: map[string]string{}, spans: map[string][]pattern.Span{}}
	add := func(path string, idx *index, s pattern.Span) {
		out.texts[path] = idx.text
		out.spans[path] = append(out.spans[path], s)
	}
	nodes, symbols := map[string][]*blockNode{}, map[*blockNode]*Symbol{}
	for _, h := range p.hits(root, query) {
		r := h.result(root)
		if info {
			for _, n := range p.referred(root, h, nodes) {
				if symbols[n] == nil {
					s := n.symbol()
					symbols[n] = &s
				}
				r.Symbols = append(r.Symbols, symbols[n])
			}
		}
		out.Hits = append(out.Hits, r)
		out.Dirs = append(out.Dirs, strings.TrimSuffix(h.path, string(filepath.Separator)+filepath.FromSlash(h.file)))
		if query.All {
			continue
		}
		add(h.path, h.idx, h.Span)
		if h.node != nil && h.node.key != "" {
			for _, o := range p.occurrences(h.node.dir, h.node.key, true) {
				add(o.path, o.idx, withValue(o))
			}
		}
	}
	slices.Sort(out.Dirs)
	out.Dirs = slices.Compact(out.Dirs)
	if len(out.Hits) == 0 {
		return out, errNothing
	}
	return out, p.ctx.Err()
}

// withValue widens the name of an argument, in a module call or a variable
// file, to its value.
func withValue(o occurrence) pattern.Span {
	out := pattern.Span{Start: o.at.start, End: o.at.end}
	if !strings.HasPrefix(strings.TrimLeft(o.idx.text[o.at.end:], " \t"), "=") {
		return out
	}
	if f, _ := hclsyntax.ParseConfig([]byte(o.idx.text), o.path, hcl.InitialPos); f != nil {
		_ = hclsyntax.VisitAll(f.Body.(*hclsyntax.Body), func(n hclsyntax.Node) hcl.Diagnostics {
			if a, ok := n.(*hclsyntax.Attribute); ok && a.NameRange.Start.Byte == out.Start {
				out.End = a.SrcRange.End.Byte
			}
			return nil
		})
	}
	return out
}

// Overlaps reports whether a range of a diagnostic touches the code.
func (a Selection) Overlaps(path string, line, column, endLine, endColumn int) bool {
	text, ok := a.texts[path]
	if !ok {
		return false
	}
	start, end := byteOffset(text, line, column), byteOffset(text, endLine, endColumn)
	return slices.ContainsFunc(a.spans[path], func(s pattern.Span) bool {
		return start < s.End && s.Start < max(end, start+1)
	})
}

// byteOffset converts a 1-based position with columns in code points.
func byteOffset(text string, line, column int) int {
	at := 0
	for ; line > 1; line-- {
		n := strings.IndexByte(text[at:], '\n')
		if n < 0 {
			return len(text)
		}
		at += n + 1
	}
	for ; column > 1 && at < len(text) && text[at] != '\n'; column-- {
		_, size := utf8.DecodeRuneInString(text[at:])
		at += size
	}
	return at
}

// outermost drops matches inside others, and those with content that the
// pattern does not mention. A change would lose that without a word.
func outermost(hits []hit, header bool) (out []hit, skipped []hit) {
	slices.SortStableFunc(hits, func(a, b hit) int {
		if c := strings.Compare(a.path, b.path); c != 0 {
			return c
		}
		return a.Start - b.Start
	})
	for _, h := range hits {
		if h.Partial && !header {
			skipped = append(skipped, h)
			continue
		}
		if n := len(out); n > 0 && out[n-1].path == h.path && h.Start < out[n-1].End {
			continue
		}
		out = append(out, h)
	}
	return out, skipped
}

func (c *Changes) skip(root string, hits []hit) {
	for _, h := range hits {
		c.Skipped = append(c.Skipped, place(root, h.path, h.idx.text, h.Start))
	}
}

// valid checks that the edits leave files that can be parsed.
func (c Changes) valid(texts map[string]string) error {
	byPath := map[string][]Edit{}
	for _, e := range c.Edits {
		byPath[e.path] = append(byPath[e.path], e)
	}
	for _, path := range slices.Sorted(maps.Keys(byPath)) {
		text, err := apply(texts[path], byPath[path])
		if err == nil {
			if _, ds := hclsyntax.ParseConfig([]byte(text), path, hcl.InitialPos); ds.HasErrors() {
				return fmt.Errorf("%s would no longer be valid: %s", byPath[path][0].Place, ds[0].Summary)
			}
		}
	}
	return nil
}

// Rewrite replaces the matches of a pattern.
func (w *Workspace) Rewrite(query Query, rewrite string) (Changes, error) {
	p, root := w.p, w.base
	hits, skipped := outermost(p.hits(root, query), false)
	out := Changes{Edits: []Edit{}, root: root}
	out.skip(root, skipped)
	texts := map[string]string{}
	for _, h := range hits {
		if text := h.expand(rewrite); text != h.idx.text[h.Start:h.End] {
			out.Edits = append(out.Edits, h.edit(root, h.Start, h.End, text))
			texts[h.path] = h.idx.text
		}
	}
	if len(hits)+len(skipped) == 0 {
		return out, errNothing
	}
	return out, errors.Join(out.valid(texts), p.ctx.Err())
}

var errNothing = errors.New("nothing matches")

// Rename changes the names of declarations everywhere. The new name can use
// the metavariables of the pattern, or $NAME for the present name.
func (w *Workspace) Rename(query Query, rewrite string) (Changes, error) {
	p, root := w.p, w.base
	hits := p.hits(root, query)
	if len(hits) == 0 {
		return Changes{}, errNothing
	}
	out := Changes{Edits: []Edit{}, root: root}
	taken := map[string]string{} // By new address in a module, the old one.
	for _, h := range hits {
		at := place(root, h.path, h.idx.text, h.Start)
		n := h.node
		if n == nil || n.key == "" {
			return Changes{}, fmt.Errorf("%s has no name to change", at)
		}
		name := strings.ReplaceAll(rewrite, "$NAME", n.name)
		if query.Pattern != nil {
			name = strings.ReplaceAll(h.expand(rewrite), "\"", "") // Labels are captured with their quotes.
		}
		if name == n.name {
			continue
		}
		key := n.dir + "\x00" + strings.TrimSuffix(n.key, n.name) + name
		if old, ok := taken[key]; ok {
			if old == n.key {
				continue // An override file declares it again.
			}
			return Changes{}, fmt.Errorf("%s and %s would both be named %s", old, n.key, name)
		}
		taken[key] = n.key
		q := params{NewName: name, Position: n.idx.pos(n.at)}
		if ok, _ := p.navigate("textDocument/prepareRename", n.dir, n.file, q); ok == nil {
			return Changes{}, fmt.Errorf("%s cannot be renamed", at)
		}
		edit, code := p.navigate("textDocument/rename", n.dir, n.file, q)
		if code != 0 {
			return Changes{}, fmt.Errorf("%s: %q is not a valid identifier or is already taken", at, name)
		}
		out.Edits = append(out.Edits, p.changes(root, edit).Edits...)
	}
	sortEdits(out.Edits)
	return out, p.ctx.Err()
}

// Delete removes blocks and arguments, unless something else refers to them.
func (w *Workspace) Delete(query Query) (Changes, error) {
	p, root := w.p, w.base
	hits, skipped := outermost(p.hits(root, query), query.Pattern == nil || query.Pattern.Header())
	if len(hits)+len(skipped) == 0 {
		return Changes{}, errNothing
	}
	out := Changes{Edits: []Edit{}, root: root}
	out.skip(root, skipped)
	texts := map[string]string{}
	hits = p.withOverrides(root, hits)
	for _, h := range hits {
		if isExpression(h.Node) || strings.HasSuffix(h.file, ".json") {
			return Changes{}, fmt.Errorf("%s is not a block or an argument in HCL syntax", place(root, h.path, h.idx.text, h.Start))
		}
		start, end := removal(h.idx.text, h.Start, h.End)
		if n := len(out.Edits); n > 0 && out.Edits[n-1].path == h.path {
			start = max(start, out.Edits[n-1].end)
		}
		out.Edits = append(out.Edits, h.edit(root, start, end, ""))
		texts[h.path] = h.idx.text
	}
	// Values for a variable go with it, wherever they are set.
	for _, h := range hits {
		if h.node == nil || !strings.HasPrefix(h.node.key, "var.") {
			continue
		}
		for _, o := range p.occurrences(h.node.dir, h.node.key, true) {
			s := withValue(o)
			if o.decl || s.End == o.at.end || strings.HasSuffix(o.path, ".json") {
				continue
			}
			start, end := removal(o.idx.text, s.Start, s.End)
			e := Edit{place(root, o.path, o.idx.text, start), o.idx.text[start:end], "", o.path, start, end}
			if !slices.ContainsFunc(out.Edits, func(x Edit) bool { return x.path == e.path && x.start < e.end && e.start < x.end }) {
				out.Edits = append(out.Edits, e)
				texts[o.path] = o.idx.text
			}
		}
	}
	sortEdits(out.Edits)
	var uses []string
	for _, h := range hits {
		if h.node == nil || h.node.key == "" {
			continue
		}
		for _, o := range p.occurrences(h.node.dir, h.node.key, true) {
			gone := o.decl || slices.ContainsFunc(out.Edits, func(e Edit) bool { return e.path == o.path && e.start <= o.at.start && o.at.end <= e.end })
			if !gone {
				uses = append(uses, fmt.Sprintf("%s refers to %s", place(root, o.path, o.idx.text, o.at.start), h.node.key))
			}
		}
	}
	if len(uses) > 0 {
		slices.Sort(uses)
		return Changes{}, errors.New("still in use:\n  " + strings.Join(slices.Compact(uses), "\n  "))
	}
	return out, errors.Join(out.valid(texts), p.ctx.Err())
}

// withOverrides adds the other parts of a declaration: the blocks of override
// files that change the blocks found, and what these change. Terraform rejects
// the former without the latter, which can be incomplete in turn.
func (p *project) withOverrides(root string, hits []hit) []hit {
	all := slices.Clone(hits)
	for _, h := range hits {
		if h.node == nil || h.node.key == "" {
			continue
		}
		for _, n := range p.nodes(root, h.node.dir) {
			path := filepath.Join(n.dir, n.file)
			if n.key == h.node.key && (n.idx.override || h.idx.override) && !slices.ContainsFunc(all, func(x hit) bool { return x.path == path && x.Start == n.start() }) {
				all = append(all, hit{Start: n.start(), End: n.end, path: path, file: n.file, idx: n.idx, node: n})
			}
		}
	}
	all, _ = outermost(all, true)
	return all
}

// removal widens a span to whole lines, with the comment that belongs to it
// and one of two blank lines that would meet.
func removal(text string, start, end int) (int, int) {
	src := []byte(text)
	first, _, last, whole := ownLines(src, start, end)
	if !whole {
		return start, end
	}
	start, end = commentsAbove(src, first), min(last+1, len(src))
	before := strings.TrimSuffix(strings.ReplaceAll(text[:start], "\r\n", "\n"), "\n")
	if start == 0 || before == "" || strings.HasSuffix(before, "\n") || strings.HasSuffix(strings.TrimRight(before, " \t"), "{") {
		end = pastBlankLine(src, end)
	}
	return start, end
}
