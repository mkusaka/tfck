// Package lsp implements the tfck editor protocol over stdio.
package lsp

import (
	"hash/maphash"
	"sort"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

type Diagnostic struct {
	ID, Certainty, Address, Provider, ProviderVersion string
	Expected, Actual, Suggestion, ProviderMessage     string
	Related                                           []Location
	ModuleCall                                        Location
	ModuleSource                                      []byte
	LinkInput                                         bool
	File, Code, Message, Severity                     string
	Start, End                                        int // zero-based byte offsets, end exclusive
	Line, Column, EndLine, EndColumn                  int // optional one-based character positions
}
type position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}
type span struct {
	Start position `json:"start"`
	End   position `json:"end"`
}
type change struct {
	Range *span  `json:"range"`
	Text  string `json:"text"`
}
type document struct {
	text    string
	lines   []int
	fixSeed maphash.Seed
}

func newDocument(text string) *document {
	lines := make([]int, 1, strings.Count(text, "\n")+1)
	for i, c := range text {
		if c == '\n' || (c == '\r' && (i+1 == len(text) || text[i+1] != '\n')) {
			lines = append(lines, i+1)
		}
	}
	return &document{text, lines, maphash.MakeSeed()}
}
func (d *document) offset(p position, utf bool) (int, bool) {
	if p.Line < 0 || p.Line >= len(d.lines) || p.Character < 0 {
		return 0, false
	}
	start := d.lines[p.Line]
	remaining := p.Character
	for i, c := range d.text[start:] {
		if remaining == 0 || c == '\r' || c == '\n' {
			return start + i, true
		}
		width := 1
		if utf {
			width = utf16.RuneLen(c)
		}
		var exact bool
		remaining, exact = consumeColumn(remaining, width)
		if !exact {
			return 0, false
		}
	}
	return len(d.text), true
}
func (d *document) pos(i int) position {
	line := sort.Search(len(d.lines), func(j int) bool { return d.lines[j] > i }) - 1
	n := 0
	for at := d.lines[line]; at < i; {
		r, width := utf8.DecodeRuneInString(d.text[at:])
		if r == '\n' || r == '\r' || width > i-at {
			break
		}
		n += utf16.RuneLen(r)
		at += width
	}
	return position{line, n}
}
func (d *document) extent(a, b int) span {
	a, b = clampByteRange(a, b, len(d.text))
	return span{d.pos(a), d.pos(b)}
}
func (d *document) diagnostic(di Diagnostic) span {
	if di.Line == 0 {
		return d.extent(di.Start, di.End)
	}
	a, _ := d.offset(position{di.Line - 1, max(0, di.Column-1)}, false)
	b, ok := d.offset(position{di.EndLine - 1, max(0, di.EndColumn-1)}, false)
	if !ok {
		_, n := utf8.DecodeRuneInString(d.text[a:])
		b = a + n
	}
	return d.extent(a, b)
}
func (d *document) apply(changes []change) (*document, bool) {
	for _, c := range changes {
		if c.Range == nil {
			d = newDocument(c.Text)
			continue
		}
		a, ok := d.offset(c.Range.Start, true)
		b, valid := d.offset(c.Range.End, true)
		if !ok || !valid || a > b {
			return nil, false
		}
		d = newDocument(d.text[:a] + c.Text + d.text[b:])
	}
	return d, true
}
