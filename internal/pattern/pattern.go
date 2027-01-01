// Package pattern matches and rewrites HCL with the pattern syntax of ast-grep.
//
// A pattern is HCL in which $NAME stands for one node, $$$NAME for any number
// of nodes, and $_ for a node that need not repeat. ast-grep parses patterns
// with a grammar that has no place for $$$ in the body of a block; here it
// works there as well.
package pattern

import (
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// mark replaces the dollar sign, which HCL does not accept in an identifier.
const mark = "µ"

const maxPattern = 64 << 10

// Pattern is a parsed pattern.
type Pattern struct {
	root *tree
	// expression patterns match anywhere inside arguments.
	expression bool
	// Exact refuses nodes that the pattern does not mention, as
	// ast-grep --strictness relaxed does.
	Exact bool
}

// Span is a range of bytes.
type Span struct{ Start, End int }

// Match is one place that a pattern describes.
type Match struct {
	Span
	Node   hclsyntax.Node
	Single map[string]Span
	Multi  map[string][]Span
	// Partial tells that the match holds more than the pattern mentions.
	Partial bool
}

// Parse reads a block, an argument or an expression.
func Parse(text string) (*Pattern, error) {
	if len(text) > maxPattern {
		return nil, errors.New("the pattern is too long")
	}
	src := encode(text)
	tokens, _ := hclsyntax.LexConfig([]byte(src), "pattern", hcl.InitialPos)
	p := &parser{src: src, tokens: tokens}
	p.skipLines()
	if items, err := p.items(false); err == nil {
		if len(items) != 1 {
			return nil, errors.New("a pattern describes one block, argument or expression")
		}
		if items[0].multi() {
			return nil, errors.New("a pattern cannot consist of $$$ alone")
		}
		return &Pattern{root: items[0]}, nil
	} else if p.structured {
		return nil, err
	}
	e, err := expression(src, tokens[:len(tokens)-1])
	if err != nil {
		return nil, errors.New("the pattern is not valid HCL")
	}
	return &Pattern{root: e, expression: true}, nil
}

var variable = regexp.MustCompile(`^\$(\$\$)?([A-Z_][A-Z0-9_]*)?`)

// encode replaces metavariables outside strings, and strings that consist of
// one, such as a quoted label.
func encode(text string) string {
	var out strings.Builder
	replace := func(s string) (string, int) {
		m := variable.FindStringSubmatch(s)
		if m == nil || m[1] == "" && m[2] == "" {
			return "", 0
		}
		if m[1] != "" {
			return mark + mark + mark + m[2], len(m[0])
		}
		return mark + m[2], len(m[0])
	}
	// Each entry is the brace depth at which an interpolation ends.
	var interpolations []int
	depth, quoted := 0, false
	for i := 0; i < len(text); {
		c := text[i]
		switch {
		case quoted && c == '\\' && i+1 < len(text):
			out.WriteString(text[i : i+2])
			i += 2
			continue
		case quoted && c == '"':
			quoted = false
		case quoted && strings.HasPrefix(text[i:], "${"):
			interpolations = append(interpolations, depth)
			depth++
			quoted = false
			out.WriteString("${")
			i += 2
			continue
		case quoted:
		case c == '"':
			if name, n := replace(text[i+1:]); n > 0 && strings.HasPrefix(text[i+1+n:], "\"") {
				out.WriteString("\"" + name + "\"")
				i += n + 2
				continue
			}
			quoted = true
		case c == '{':
			depth++
		case c == '}':
			depth--
			if n := len(interpolations); n > 0 && interpolations[n-1] == depth {
				interpolations, quoted = interpolations[:n-1], true
			}
		case c == '$':
			if name, n := replace(text[i:]); n > 0 {
				out.WriteString(name)
				i += n
				continue
			}
		}
		out.WriteByte(c)
		i++
	}
	return out.String()
}

type parser struct {
	src        string
	tokens     hclsyntax.Tokens
	pos        int
	structured bool // It has a block or an argument, so it is no expression.
}

func (p *parser) peek(n int) hclsyntax.Token {
	if p.pos+n >= len(p.tokens) {
		return p.tokens[len(p.tokens)-1]
	}
	return p.tokens[p.pos+n]
}

func (p *parser) skipLines() {
	for t := p.peek(0).Type; t == hclsyntax.TokenNewline || t == hclsyntax.TokenComment; t = p.peek(0).Type {
		p.pos++
	}
}

func isMulti(t hclsyntax.Token) bool {
	return t.Type == hclsyntax.TokenIdent && strings.HasPrefix(string(t.Bytes), mark+mark+mark)
}

func leaf(text string) *tree { return &tree{kind: "leaf", text: text} }

// items reads the content of a body. Unlike HCL, several items may share a
// line, because patterns are usually written on one.
func (p *parser) items(inner bool) ([]*tree, error) {
	bad := errors.New("the pattern is not valid HCL")
	var out []*tree
	for {
		p.skipLines()
		t := p.peek(0)
		switch {
		case t.Type == hclsyntax.TokenEOF && !inner, t.Type == hclsyntax.TokenCBrace && inner:
			return out, nil
		case isMulti(t):
			out = append(out, leaf(string(t.Bytes)))
			p.pos++
			continue
		case t.Type != hclsyntax.TokenIdent:
			return nil, bad
		}
		name := string(t.Bytes)
		if p.peek(1).Type == hclsyntax.TokenEqual {
			p.structured = true
			p.pos += 2
			start := p.pos
			p.pos = p.expressionEnd()
			e, err := expression(p.src, p.tokens[start:p.pos])
			if err != nil {
				return nil, bad
			}
			out = append(out, &tree{kind: "attribute", children: []*tree{leaf(name), e}})
			continue
		}
		block := &tree{kind: "block", children: []*tree{leaf(name)}}
		p.pos++
		for p.peek(0).Type != hclsyntax.TokenOBrace {
			// resource "a" "b" without a body finds the block as well.
			if len(block.children) > 1 && (p.peek(0).Type == hclsyntax.TokenEOF || p.peek(0).Type == hclsyntax.TokenNewline) {
				break
			}
			switch t := p.peek(0); t.Type {
			case hclsyntax.TokenIdent:
				block.children = append(block.children, leaf(string(t.Bytes)))
				p.pos++
			case hclsyntax.TokenOQuote:
				start := t.Range.Start.Byte
				for p.peek(0).Type != hclsyntax.TokenCQuote {
					if p.peek(0).Type == hclsyntax.TokenEOF {
						return nil, bad
					}
					p.pos++
				}
				block.children = append(block.children, leaf(p.src[start:p.peek(0).Range.End.Byte]))
				p.pos++
			default:
				return nil, bad
			}
		}
		p.structured = true
		if p.peek(0).Type != hclsyntax.TokenOBrace {
			out = append(out, block)
			continue
		}
		p.pos++
		items, err := p.items(true)
		if err != nil {
			return nil, err
		}
		p.pos++
		block.children = append(block.children, &tree{kind: "body", children: items})
		out = append(out, block)
	}
}

// expressionEnd finds where the value of an argument stops: at the end of the
// line, at the brace that closes the block, or where another item starts.
func (p *parser) expressionEnd() int {
	depth := 0
	for i := p.pos; ; i++ {
		t := p.tokens[min(i, len(p.tokens)-1)]
		switch t.Type {
		case hclsyntax.TokenEOF:
			return i
		case hclsyntax.TokenOBrace, hclsyntax.TokenOBrack, hclsyntax.TokenOParen, hclsyntax.TokenTemplateInterp, hclsyntax.TokenTemplateControl:
			depth++
		case hclsyntax.TokenCBrace, hclsyntax.TokenCBrack, hclsyntax.TokenCParen, hclsyntax.TokenTemplateSeqEnd:
			if depth == 0 {
				return i
			}
			depth--
		case hclsyntax.TokenNewline, hclsyntax.TokenComment:
			if depth == 0 {
				return i
			}
		case hclsyntax.TokenIdent:
			if depth > 0 || i == p.pos {
				continue
			}
			switch p.tokens[i-1].Type {
			case hclsyntax.TokenIdent, hclsyntax.TokenNumberLit, hclsyntax.TokenCQuote, hclsyntax.TokenCBrace, hclsyntax.TokenCBrack, hclsyntax.TokenCParen:
				return i // Two operands in a row.
			}
		}
	}
}

// expression parses tokens after giving $$$ in an object the form of an item.
func expression(src string, tokens hclsyntax.Tokens) (*tree, error) {
	if len(tokens) == 0 {
		return nil, errors.New("missing expression")
	}
	var b strings.Builder
	last := tokens[0].Range.Start.Byte
	var stack []hclsyntax.TokenType
	for i, t := range tokens {
		switch t.Type {
		case hclsyntax.TokenOBrace, hclsyntax.TokenOBrack, hclsyntax.TokenOParen:
			stack = append(stack, t.Type)
		case hclsyntax.TokenCBrace, hclsyntax.TokenCBrack, hclsyntax.TokenCParen:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}
		if isMulti(t) && len(stack) > 0 && stack[len(stack)-1] == hclsyntax.TokenOBrace && i > 0 {
			switch tokens[i-1].Type {
			case hclsyntax.TokenOBrace, hclsyntax.TokenComma, hclsyntax.TokenNewline:
				b.WriteString(src[last:t.Range.End.Byte] + " = null")
				last = t.Range.End.Byte
			}
		}
	}
	b.WriteString(src[last:tokens[len(tokens)-1].Range.End.Byte])
	text := strings.TrimSpace(b.String())
	if strings.Contains(text, "<<") {
		text += "\n" // A heredoc ends with its line.
	}
	e, ds := hclsyntax.ParseExpression([]byte(text), "pattern", hcl.InitialPos)
	if ds.HasErrors() {
		return nil, errors.New("invalid expression")
	}
	return build(e, text), nil
}

// Header reports whether the pattern is a block without a body, which stands
// for the whole block.
func (p *Pattern) Header() bool { return p.root.kind == "block" && p.root.prefix() }

// Find returns the matches in source order. Matches can contain each other.
func (p *Pattern) Find(body *hclsyntax.Body, src string) []Match {
	var out []Match
	_ = hclsyntax.VisitAll(body, func(n hclsyntax.Node) hcl.Diagnostics {
		switch x := n.(type) {
		case *hclsyntax.Attribute, *hclsyntax.Block:
			if p.expression {
				return nil
			}
		case hclsyntax.Expression:
			if !p.expression || fragment(x) {
				return nil
			}
		default:
			return nil
		}
		t := build(n, src)
		if t == nil || t.kind == "leaf" && t.text == "" {
			return nil
		}
		if p.expression && t.kind == "traversal" && !p.Exact {
			// var.a finds the start of var.a.b, and only that is replaced.
			switch k := len(p.root.children); {
			case p.root.kind != "traversal":
				return nil // The start is a node of its own.
			case k < len(t.children) && !slices.ContainsFunc(p.root.children, (*tree).multi):
				t.children = t.children[:k]
				t.span.End = t.children[k-1].span.End
			}
		}
		b := bindings{src: src, exact: p.Exact, single: map[string]Span{}, multi: map[string][]Span{}}
		if b.match(p.root, t) {
			m := Match{Span: t.span, Node: n, Single: b.single, Multi: b.multi, Partial: b.partial}
			if k := len(out); m.valid() && (k == 0 || out[k-1].Span != m.Span) {
				out = append(out, m)
			}
		}
		return nil
	})
	sortMatches(out)
	return out
}

// valid rejects matches in unfinished code, whose nodes can end before they
// start.
func (m Match) valid() bool {
	spans := []Span{m.Span}
	spans = slices.AppendSeq(spans, maps.Values(m.Single))
	for _, s := range m.Multi {
		spans = append(spans, s...)
	}
	return !slices.ContainsFunc(spans, func(s Span) bool { return s.Start < 0 || s.End < s.Start })
}

// Expand fills a rewrite with the captured text. Lines after the first take
// the indentation of the place that is replaced.
func (m Match) Expand(rewrite, src string) string {
	line := src[strings.LastIndexByte(src[:m.Start], '\n')+1 : m.Start]
	indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
	var out strings.Builder
	for i := 0; i < len(rewrite); {
		if v := variable.FindStringSubmatch(rewrite[i:]); v != nil && v[2] != "" {
			text, known := "", false
			if spans, ok := m.Multi[v[2]]; ok && v[1] != "" {
				known = true
				if len(spans) > 0 {
					text = src[spans[0].Start:spans[len(spans)-1].End]
				}
			} else if s, ok := m.Single[v[2]]; ok && v[1] == "" {
				text, known = src[s.Start:s.End], true
			}
			if !known {
				text = v[0]
			}
			out.WriteString(text)
			i += len(v[0])
			continue
		}
		out.WriteByte(rewrite[i])
		if rewrite[i] == '\n' {
			out.WriteString(indent)
		}
		i++
	}
	return out.String()
}
