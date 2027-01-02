package pattern

import (
	"maps"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// tree is a uniform view of the syntax. A leaf compares by its source text, so
// 1 and 1.0 differ, and comments and layout do not count.
type tree struct {
	kind, text string
	children   []*tree
	span       Span
}

func (t *tree) multi() bool { return t.kind == "leaf" && strings.HasPrefix(t.text, mark+mark+mark) }

// variable returns the name of a single metavariable.
func (t *tree) variable() (string, bool) {
	if t.kind != "leaf" || t.multi() {
		return "", false
	}
	return strings.CutPrefix(t.text, mark)
}

func spanOf(r hcl.Range) Span { return Span{r.Start.Byte, r.End.Byte} }

type builder struct{ src string }

func build(n hclsyntax.Node, src string) *tree { return builder{src}.node(n) }

func (b builder) leaf(r hcl.Range) *tree {
	s := spanOf(r)
	if s.Start < 0 || s.End > len(b.src) || s.Start > s.End {
		return &tree{kind: "leaf"}
	}
	return &tree{kind: "leaf", text: b.src[s.Start:s.End], span: s}
}

func (b builder) between(start, end int) *tree {
	if start < 0 || end > len(b.src) || start > end {
		return &tree{kind: "leaf"}
	}
	text := b.src[start:end]
	trimmed := strings.TrimSpace(text)
	at := start + strings.Index(text, trimmed)
	return &tree{kind: "leaf", text: trimmed, span: Span{at, at + len(trimmed)}}
}

func (b builder) steps(steps hcl.Traversal) (out []*tree) {
	for _, step := range steps {
		r := step.SourceRange()
		s := b.leaf(r)
		text := strings.TrimSpace(s.text)
		name := strings.TrimSpace(strings.TrimPrefix(text, "."))
		if a, ok := step.(hcl.TraverseAttr); ok && strings.HasSuffix(name, a.Name) {
			if strings.HasPrefix(a.Name, mark+mark+mark) {
				out = append(out, leaf(a.Name)) // Any number of steps.
				continue
			}
			at := Span{s.span.End - len(a.Name), s.span.End}
			out = append(out, &tree{kind: "get", span: s.span, children: []*tree{{kind: "leaf", text: a.Name, span: at}}})
			continue
		}
		inner := strings.TrimSpace(strings.Trim(text, "[]"))
		at := s.span.Start + strings.Index(s.text, inner)
		out = append(out, &tree{kind: "index", span: s.span, children: []*tree{{kind: "leaf", text: inner, span: Span{at, at + len(inner)}}}})
	}
	return out
}

// fragment reports whether an expression is the part behind a splat, which
// cannot stand alone.
func fragment(e hclsyntax.Expression) bool {
	for {
		switch x := e.(type) {
		case *hclsyntax.AnonSymbolExpr:
			return true
		case *hclsyntax.RelativeTraversalExpr:
			e = x.Source
		case *hclsyntax.IndexExpr:
			e = x.Collection
		case *hclsyntax.SplatExpr:
			e = x.Source
		default:
			return false
		}
	}
}

// chain lists a root and the steps after it. HCL has separate nodes for a[0]
// and a[b], which look the same in a pattern.
func (b builder) chain(e hclsyntax.Expression) []*tree {
	switch x := e.(type) {
	case *hclsyntax.ScopeTraversalExpr:
		return append([]*tree{b.leaf(x.Traversal[0].SourceRange())}, b.steps(x.Traversal[1:])...)
	case *hclsyntax.RelativeTraversalExpr:
		return append(b.chain(x.Source), b.steps(x.Traversal)...)
	case *hclsyntax.IndexExpr:
		return append(b.chain(x.Collection), &tree{kind: "index", span: spanOf(x.BracketRange), children: []*tree{b.node(x.Key)}})
	case *hclsyntax.SplatExpr:
		marker := b.leaf(x.MarkerRange)
		return append(append(b.chain(x.Source), &tree{kind: "splat", text: strings.Trim(marker.text, "[]. "), span: marker.span}), b.chain(x.Each)...)
	case *hclsyntax.AnonSymbolExpr:
		return nil
	}
	return []*tree{b.node(e)}
}

func (b builder) node(n hclsyntax.Node) *tree {
	out := &tree{span: spanOf(n.Range())}
	add := func(nodes ...hclsyntax.Node) {
		for _, n := range nodes {
			if n != nil {
				out.children = append(out.children, b.node(n))
			}
		}
	}
	switch x := n.(type) {
	case *hclsyntax.Attribute:
		out.kind, out.span = "attribute", spanOf(x.SrcRange)
		out.children = []*tree{b.leaf(x.NameRange)}
		add(x.Expr)
	case *hclsyntax.Block:
		out.kind, out.span = "block", Span{x.TypeRange.Start.Byte, x.CloseBraceRange.End.Byte}
		out.children = []*tree{b.leaf(x.TypeRange)}
		for _, r := range x.LabelRanges {
			out.children = append(out.children, b.leaf(r))
		}
		add(x.Body)
	case *hclsyntax.Body:
		out.kind = "body"
		for _, a := range x.Attributes {
			add(a)
		}
		for _, inner := range x.Blocks {
			add(inner)
		}
		slices.SortFunc(out.children, func(a, b *tree) int { return a.span.Start - b.span.Start })
	case *hclsyntax.ScopeTraversalExpr, *hclsyntax.RelativeTraversalExpr, *hclsyntax.IndexExpr, *hclsyntax.SplatExpr:
		out.kind, out.children = "traversal", b.chain(x.(hclsyntax.Expression))
		if len(out.children) == 1 {
			return out.children[0]
		}
	case *hclsyntax.FunctionCallExpr:
		out.kind = "call"
		out.children = []*tree{b.leaf(x.NameRange)}
		if len(x.Args) > 0 {
			args := &tree{kind: "arguments"}
			for _, a := range x.Args {
				args.children = append(args.children, b.node(a))
			}
			if x.ExpandFinal {
				args.children = append(args.children, leaf("..."))
			}
			args.span = b.between(args.children[0].span.Start, x.CloseParenRange.Start.Byte).span
			out.children = append(out.children, args)
		}
	case *hclsyntax.ConditionalExpr:
		out.kind = "conditional"
		add(x.Condition, x.TrueResult, x.FalseResult)
	case *hclsyntax.TupleConsExpr:
		out.kind = "tuple"
		for _, e := range x.Exprs {
			add(e)
		}
	case *hclsyntax.ObjectConsExpr:
		out.kind = "object"
		for _, item := range x.Items {
			key, value := b.node(item.KeyExpr), b.node(item.ValueExpr)
			if key.multi() {
				out.children = append(out.children, key)
				continue
			}
			out.children = append(out.children, &tree{kind: "item", children: []*tree{key, value}, span: Span{key.span.Start, value.span.End}})
		}
	case *hclsyntax.ObjectConsKeyExpr:
		return b.node(x.Wrapped)
	case *hclsyntax.ForExpr:
		out.kind = "for"
		out.children = []*tree{leaf(x.KeyVar), leaf(x.ValVar)}
		add(x.CollExpr)
		if x.KeyExpr != nil {
			add(x.KeyExpr)
		}
		add(x.ValExpr)
		if x.CondExpr != nil {
			out.children = append(out.children, leaf("if"))
			add(x.CondExpr)
		}
		if x.Group {
			out.children = append(out.children, leaf("..."))
		}
	case *hclsyntax.AnonSymbolExpr:
		return &tree{kind: "leaf", span: out.span}
	case *hclsyntax.BinaryOpExpr:
		out.kind = "binary"
		left, right := b.node(x.LHS), b.node(x.RHS)
		out.children = []*tree{left, b.between(left.span.End, right.span.Start), right}
	case *hclsyntax.UnaryOpExpr:
		out.kind = "unary"
		out.children = []*tree{b.leaf(x.SymbolRange)}
		add(x.Val)
	case *hclsyntax.ParenthesesExpr:
		out.kind = "parentheses"
		add(x.Expression)
	case *hclsyntax.TemplateWrapExpr:
		out.kind = "template"
		add(x.Wrapped)
	case *hclsyntax.TemplateExpr:
		if x.IsStringLiteral() || len(x.Parts) == 0 {
			return b.leaf(x.SrcRange)
		}
		out.kind = "template"
		for _, p := range x.Parts {
			add(p)
		}
	default:
		return b.leaf(n.Range())
	}
	return out
}

type bindings struct {
	src string
	// exact refuses nodes that the pattern does not mention; partial records
	// that there were some.
	exact, partial bool

	single map[string]Span
	multi  map[string][]Span
}

func (b *bindings) clone() bindings {
	out := bindings{src: b.src, exact: b.exact, partial: b.partial, single: map[string]Span{}, multi: map[string][]Span{}}
	maps.Copy(out.single, b.single)
	maps.Copy(out.multi, b.multi)
	return out
}

func (b *bindings) text(s Span) string { return b.src[s.Start:s.End] }

func (b *bindings) match(p, t *tree) bool {
	name, ok := p.variable()
	if !ok {
		// A quoted metavariable stands for a quoted name.
		if inner, quoted := strings.CutPrefix(p.text, "\""+mark); quoted && p.kind == "leaf" && strings.HasPrefix(t.text, "\"") && t.kind == "leaf" && len(t.text) >= 2 {
			return b.bind(strings.TrimSuffix(inner, "\""), Span{t.span.Start + 1, t.span.End - 1})
		}
		if t.kind == "traversal" && p.kind != "traversal" && !b.exact {
			b.partial = true // f(a) finds f(a)[0].
			return b.match(p, t.children[0])
		}
		if p.kind == "arguments" && t.kind == "arguments" && len(p.children) == 1 {
			if name, ok := p.children[0].variable(); ok && !b.exact {
				return b.bind(name, t.span) // As in ast-grep, f($X) takes all arguments.
			}
		}
		return p.kind == t.kind && p.text == t.text && b.sequence(p.children, t.children, p.prefix())
	}
	return b.bind(name, t.span)
}

func (b *bindings) bind(name string, s Span) bool {
	if strings.HasPrefix(name, "_") {
		return true
	}
	if old, seen := b.single[name]; seen {
		return b.text(old) == b.text(s)
	}
	b.single[name] = s
	return true
}

// prefix reports whether further nodes may follow the ones in the pattern. As
// in ast-grep, that is so where no closing token ends the list: f(a) finds
// f(a, b), and a block finds one that goes on after the given items.
func (t *tree) prefix() bool {
	switch t.kind {
	case "body", "arguments", "traversal":
		return len(t.children) > 0
	case "block":
		return t.children[len(t.children)-1].kind == "leaf"
	}
	return false
}

// sequence matches in order. $$$ takes as few nodes as the rest allows.
func (b *bindings) sequence(ps, ts []*tree, prefix bool) bool {
	if len(ps) == 0 {
		if len(ts) > 0 {
			b.partial = true
			return prefix && !b.exact
		}
		return true
	}
	if len(ps) == 1 && ps[0].multi() {
		return b.bindMulti(ps[0], ts)
	}
	if args := ps[0]; len(ts) == 0 && args.kind == "arguments" && len(args.children) == 1 && args.children[0].multi() {
		return b.bindMulti(args.children[0], nil) // f($$$A) finds f().
	}
	if !ps[0].multi() {
		return len(ts) > 0 && b.match(ps[0], ts[0]) && b.sequence(ps[1:], ts[1:], prefix)
	}
	for n := 0; n <= len(ts); n++ {
		attempt := b.clone()
		if attempt.bindMulti(ps[0], ts[:n]) && attempt.sequence(ps[1:], ts[n:], prefix) {
			*b = attempt
			return true
		}
	}
	return false
}

func (b *bindings) bindMulti(p *tree, ts []*tree) bool {
	name := strings.TrimPrefix(p.text, mark+mark+mark)
	if name != "" && !strings.HasPrefix(name, "_") {
		spans := make([]Span, 0, len(ts))
		for _, t := range ts {
			s := t.span
			if t.kind == "get" {
				s = t.children[0].span // The pattern has the dot already.
			}
			spans = append(spans, s)
		}
		b.multi[name] = spans
	}
	return true
}

func sortMatches(ms []Match) {
	slices.SortStableFunc(ms, func(a, b Match) int {
		if a.Start != b.Start {
			return a.Start - b.Start
		}
		return b.End - a.End
	})
}
