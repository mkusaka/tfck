// Package selector finds nodes of a tree with a subset of the esquery syntax,
// which itself follows CSS selectors.
package selector

import (
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A Node is a block of a configuration.
type Node interface {
	Is(kind string) bool
	Name() string
	// Field returns the text of an argument, or of metadata such as @file.
	Field(path string) (string, bool)
	Unused() bool
	Parent() Node // nil for a top-level block
	Children() []Node
}

// Selector is a parsed list of alternatives.
type Selector []complexSelector

type complexSelector struct {
	compound compound
	left     *complexSelector
	child    bool // left must be the parent, not any ancestor.
}

type compound struct {
	kind, name string
	tests      []func(Node) bool
}

// Match reports whether a node satisfies any alternative.
func (s Selector) Match(n Node) bool {
	return slices.ContainsFunc(s, func(c complexSelector) bool { return c.match(n) })
}

func (c complexSelector) match(n Node) bool {
	if c.compound.kind != "" && !n.Is(c.compound.kind) || c.compound.name != "" && n.Name() != c.compound.name {
		return false
	}
	for _, test := range c.compound.tests {
		if !test(n) {
			return false
		}
	}
	if c.left == nil {
		return true
	}
	for p := n.Parent(); p != nil; p = p.Parent() {
		if c.left.match(p) {
			return true
		}
		if c.child {
			return false
		}
	}
	return false
}

func descendant(n Node, match func(Node) bool) bool {
	return slices.ContainsFunc(n.Children(), func(child Node) bool { return match(child) || descendant(child, match) })
}

const maxDepth = 32

type parser struct {
	text  string
	pos   int
	depth int
}

// Parse reads a selector. Errors point at the character that is not understood.
func Parse(text string) (Selector, error) {
	if len(text) > 4096 {
		return nil, errors.New("selector is too long")
	}
	p := &parser{text: text}
	s, err := p.list()
	if err == nil && p.pos < len(p.text) {
		err = p.unexpected()
	}
	return s, err
}

func (p *parser) unexpected() error {
	if p.pos >= len(p.text) {
		return errors.New("selector ends too early")
	}
	r, _ := utf8.DecodeRuneInString(p.text[p.pos:])
	return fmt.Errorf("unexpected %q at character %d of the selector", r, utf8.RuneCountInString(p.text[:p.pos])+1)
}

func (p *parser) space() bool {
	start := p.pos
	for p.pos < len(p.text) && strings.ContainsRune(" \t\r\n", rune(p.text[p.pos])) {
		p.pos++
	}
	return p.pos > start
}

func (p *parser) take(token string) bool {
	if strings.HasPrefix(p.text[p.pos:], token) {
		p.pos += len(token)
		return true
	}
	return false
}

func (p *parser) word() string {
	start := p.pos
	for p.pos < len(p.text) {
		r, size := utf8.DecodeRuneInString(p.text[p.pos:])
		if r != '_' && r != '-' && !unicode.IsLetter(r) && !unicode.IsNumber(r) {
			break
		}
		p.pos += size
	}
	return p.text[start:p.pos]
}

func (p *parser) list() (Selector, error) {
	if p.depth++; p.depth > maxDepth {
		return nil, errors.New("selector is nested too deeply")
	}
	defer func() { p.depth-- }()
	var out Selector
	for {
		c, err := p.complex()
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
		if p.space(); !p.take(",") {
			return out, nil
		}
	}
}

func (p *parser) complex() (*complexSelector, error) {
	p.space()
	first, err := p.compound()
	if err != nil {
		return nil, err
	}
	out := &complexSelector{compound: first}
	for {
		spaced := p.space()
		child := p.take(">")
		p.space()
		if !child && (!spaced || p.pos == len(p.text) || strings.ContainsRune(",)", rune(p.text[p.pos]))) {
			return out, nil
		}
		next, err := p.compound()
		if err != nil {
			return nil, err
		}
		out = &complexSelector{compound: next, left: out, child: child}
	}
}

func (p *parser) compound() (compound, error) {
	var c compound
	start := p.pos
	if !p.take("*") {
		c.kind = p.word()
	}
	if p.take("#") {
		if c.name = p.word(); c.name == "" {
			return c, p.unexpected()
		}
	}
	for {
		var test func(Node) bool
		var err error
		switch {
		case p.take("["):
			test, err = p.attribute()
		case p.take(":"):
			test, err = p.pseudo()
		default:
			if p.pos == start {
				return c, p.unexpected()
			}
			return c, nil
		}
		if err != nil {
			return c, err
		}
		c.tests = append(c.tests, test)
	}
}

func (p *parser) pseudo() (func(Node) bool, error) {
	at := p.pos
	name := p.word()
	if name == "unused" {
		return Node.Unused, nil
	}
	if name != "not" && name != "has" && name != "is" && name != "matches" {
		p.pos = at
		return nil, p.unexpected()
	}
	if !p.take("(") {
		return nil, p.unexpected()
	}
	inner, err := p.list()
	if err != nil {
		return nil, err
	}
	if p.space(); !p.take(")") {
		return nil, p.unexpected()
	}
	switch name {
	case "not":
		return func(n Node) bool { return !inner.Match(n) }, nil
	case "has":
		return func(n Node) bool { return descendant(n, inner.Match) }, nil
	}
	return inner.Match, nil
}

func (p *parser) attribute() (func(Node) bool, error) {
	p.space()
	start := p.pos
	p.take("@")
	for p.word() != "" && p.take(".") {
	}
	path := p.text[start:p.pos]
	if strings.TrimPrefix(path, "@") == "" || strings.HasSuffix(path, ".") {
		return nil, p.unexpected()
	}
	p.space()
	if p.take("]") {
		return func(n Node) bool { _, ok := n.Field(path); return ok }, nil
	}
	op := ""
	for _, candidate := range []string{"!=", "^=", "$=", "*=", ">=", "<=", "=", ">", "<"} {
		if p.take(candidate) {
			op = candidate
			break
		}
	}
	if op == "" {
		return nil, p.unexpected()
	}
	p.space()
	test, err := p.value(op)
	if err != nil {
		return nil, err
	}
	if p.space(); !p.take("]") {
		return nil, p.unexpected()
	}
	return func(n Node) bool {
		got, ok := n.Field(path)
		// As in esquery, != also holds for a node without the field.
		return ok && test(got) || !ok && op == "!="
	}, nil
}

func (p *parser) value(op string) (func(string) bool, error) {
	if p.pos < len(p.text) && p.text[p.pos] == '/' {
		end := p.pos + 1
		for end < len(p.text) && p.text[end] != '/' {
			if p.text[end] == '\\' {
				end++
			}
			end++
		}
		if end >= len(p.text) || op != "=" && op != "!=" {
			return nil, p.unexpected()
		}
		pattern := p.text[p.pos+1 : end]
		p.pos = end + 1
		if p.take("i") {
			pattern = "(?i)" + pattern
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return nil, errors.New("invalid regular expression in the selector")
		}
		return func(got string) bool { return re.MatchString(got) == (op == "=") }, nil
	}
	var want string
	if p.pos < len(p.text) && (p.text[p.pos] == '"' || p.text[p.pos] == '\'') {
		quote := p.text[p.pos]
		var b strings.Builder
		p.pos++
		for {
			if p.pos >= len(p.text) {
				return nil, p.unexpected()
			}
			c := p.text[p.pos]
			p.pos++
			if c == quote {
				break
			}
			if c == '\\' && p.pos < len(p.text) {
				c = p.text[p.pos]
				p.pos++
			}
			b.WriteByte(c)
		}
		want = b.String()
	} else {
		start := p.pos
		for p.word() != "" && p.take(".") {
		}
		if want = p.text[start:p.pos]; want == "" {
			return nil, p.unexpected()
		}
	}
	switch op {
	case "=":
		return func(got string) bool { return got == want }, nil
	case "!=":
		return func(got string) bool { return got != want }, nil
	case "^=":
		return func(got string) bool { return strings.HasPrefix(got, want) }, nil
	case "$=":
		return func(got string) bool { return strings.HasSuffix(got, want) }, nil
	case "*=":
		return func(got string) bool { return strings.Contains(got, want) }, nil
	}
	limit, ok := new(big.Float).SetString(want)
	if !ok {
		return nil, fmt.Errorf("%s needs a number", op)
	}
	return func(got string) bool {
		n, ok := new(big.Float).SetString(got)
		if !ok {
			return false
		}
		c := n.Cmp(limit)
		return op == ">" && c > 0 || op == "<" && c < 0 || op == ">=" && c >= 0 || op == "<=" && c <= 0
	}, nil
}
