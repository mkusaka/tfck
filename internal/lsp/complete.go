package lsp

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
)

// Candidate is something that can follow unfinished code.
type Candidate struct {
	Text     string `json:"text"`
	Detail   string `json:"detail,omitempty"`
	Docs     string `json:"docs,omitempty"`
	Declared *Place `json:"declared,omitempty"`
}

// Complete lists what can follow text. The text stands at the position of the
// query, or in a new file of the module at dir.
func (w *Workspace) Complete(query Query, dir, text string, arguments Completer) ([]Candidate, error) {
	name := "tfck-complete.tf"
	var source string
	var pos int
	if query.File != "" {
		path, err := filepath.Abs(query.File)
		if err != nil {
			return nil, err
		}
		dir, name = filepath.Split(path)
		dir = filepath.Clean(dir)
		idx := w.p.module(dir).files[name]
		if idx == nil || !strings.HasSuffix(name, ".tf") {
			return nil, errors.New("--complete needs a position in a .tf file")
		}
		at := byteOffset(idx.text, query.Line, query.Column)
		before, tail := unfinished(text)
		source, pos = idx.text[:at]+before+tail+idx.text[at:], at+len(before)
	} else {
		before, tail := unfinished(text)
		source, pos = before+"\n"+strings.TrimPrefix(tail, "\n")+"\n", len(before)
		if quoted, rest, ok := strings.Cut(tail, "\n"); ok {
			source = before + quoted + "\n" + rest + "\n"
		}
	}
	doc := newDocument(source)
	p := projects{}.project(w.p.ctx, nil)
	p.dirs = w.p.dirs
	p.open[dir] = map[string]*document{name: doc}
	at := params{Position: doc.pos(pos)}
	items := p.completeOutput(dir, name, at)
	if items == nil {
		var whole bool
		items, whole = complete(doc, pos, func(text, kind string, labels, path []string) []Argument {
			return arguments(dir, map[string][]byte{name: []byte(text)}, kind, labels, path)
		})
		if m := p.module(dir); !whole {
			more, _ := m.completion(m.files[name], pos).([]object)
			items = append(items, more...)
		}
	}
	slices.SortStableFunc(items, func(a, b object) int {
		x, _ := a["sortText"].(string)
		y, _ := b["sortText"].(string)
		if (x == "") != (y == "") {
			return strings.Compare(y, x) // Those with an order come first.
		}
		return strings.Compare(x, y)
	})
	// Names of declarations lead to their documentation.
	prefix := source[len(strings.TrimRightFunc(source[:pos], func(r rune) bool { return !separator(r) })):pos]
	parent, _, dotted := strings.CutLast(prefix, ".")
	known := map[string]*blockNode{}
	if dotted {
		home, key := dir, parent
		if call, ok := strings.CutPrefix(parent, "module."); ok {
			for _, n := range p.module(dir).names {
				for _, c := range p.module(dir).files[n].calls {
					if child := callee(dir, c); c.name == call && child != "" {
						home, key = child, "output"
					}
				}
			}
		}
		for _, n := range p.nodes(w.base, home) {
			if rest, ok := strings.CutPrefix(n.key, key+"."); ok {
				known[rest] = n
			}
		}
	}
	out := []Candidate{}
	for _, item := range items {
		c := Candidate{Text: item["label"].(string)}
		c.Detail, _ = item["detail"].(string)
		c.Docs, _ = item["documentation"].(string)
		if n := known[c.Text]; n != nil {
			at := place(w.base, filepath.Join(n.dir, n.file), n.idx.text, n.at)
			c.Declared = &at
			if docs := n.docs(); docs != "" {
				c.Docs = docs
			}
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, errors.New("nothing can be suggested here")
	}
	return out, w.p.ctx.Err()
}

// unfinished prepares typed text: every block gets lines of its own, and tail
// closes what is open, so that the rest of the file still parses.
func unfinished(text string) (before, tail string) {
	var out strings.Builder
	var open []byte
	quoted := false
	previous := byte('\n') // The last character that is not a space.
	for i := 0; i < len(text); i++ {
		c := text[i]
		out.WriteByte(c)
		switch {
		case quoted && c == '\\' && i+1 < len(text):
			i++
			out.WriteByte(text[i])
			continue
		case quoted && strings.HasPrefix(text[i:], "${"):
			i++
			out.WriteByte('{')
			open, quoted = append(open, '"', '}'), false
		case c == '"':
			quoted = !quoted
		case quoted:
		case c == '{':
			open = append(open, '}')
			if strings.IndexByte("=:([,?{", previous) < 0 {
				out.WriteByte('\n')
			}
		case c == '[':
			open = append(open, ']')
		case c == '(':
			open = append(open, ')')
		case (c == '}' || c == ']' || c == ')') && len(open) > 0:
			open = open[:len(open)-1]
			if n := len(open); n > 0 && open[n-1] == '"' {
				open, quoted = open[:n-1], true
			}
		}
		if c != ' ' && c != '\t' {
			previous = c
		}
	}
	var end strings.Builder
	if quoted {
		end.WriteByte('"')
	}
	end.WriteByte('\n')
	for _, c := range slices.Backward(open) {
		end.WriteByte(c)
		if c == '}' {
			end.WriteByte('\n')
		}
	}
	if quoted || len(open) > 0 {
		return out.String(), end.String()
	}
	return out.String(), ""
}
