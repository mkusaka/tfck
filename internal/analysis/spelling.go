package analysis

import (
	"bytes"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

// untypedRead is an attribute of a value with the type any.
type untypedRead struct {
	base, name string
	argument   string // That receives the value.
	at         hcl.Range
}

// checkSpelling looks for misspelled attributes of values with the type any.
// Terraform finds them only when a caller passes a value, and behind try or
// lookup never. A name is reported if nothing else in the configuration has this
// spelling, and the argument that receives the value, or an attribute that is
// read elsewhere from the same value, is one letter away.
func (m *module) checkSpelling() {
	if m.Rules["TFCK_SPELLING"] == "off" || !m.hasUntypedInput() {
		return
	}
	var reads []untypedRead
	for _, key := range sorted(m.items) {
		d := m.items[key]
		if d.expr != nil {
			m.untypedReads(d.expr, "", nil, &reads)
		} else if body, ok := d.block.Body.(*hclsyntax.Body); ok && d.block.Type != "variable" {
			scope := map[string]cty.Type{}
			if a := body.Attributes["for_each"]; a != nil {
				scope["each"] = m.iteratorType(a.Expr, nil)
			}
			m.untypedBody(body, scope, &reads)
		}
	}
	siblings := map[string]map[string]bool{}
	for _, r := range reads {
		if siblings[r.base] == nil {
			siblings[r.base] = map[string]bool{}
		}
		siblings[r.base][r.name] = true
	}
	for _, r := range reads {
		right := ""
		if misspells(r.name, r.argument) {
			right = r.argument
		} else {
			for _, other := range sorted(siblings[r.base]) {
				if misspells(r.name, other) && m.spelled(other) > 1 {
					right = other
				}
			}
		}
		if right != "" && m.spelled(r.name) == 1 {
			m.addDetails(provider.Details{Actual: r.name, Suggestion: right}, "TFCK_SPELLING", "warning",
				"Nothing else is spelled "+r.name+", and "+r.base+" can have any attribute", r.at)
		}
	}
}

func (m *module) hasUntypedInput() bool {
	for key, d := range m.items {
		if strings.HasPrefix(key, "var.") && (d.exact == cty.NilType || d.exact.HasDynamicTypes()) {
			return true
		}
	}
	return false
}

func (m *module) iteratorType(e hcl.Expression, scope map[string]cty.Type) cty.Type {
	return cty.Object(map[string]cty.Type{"key": cty.String, "value": iteratedType(m.exactType(e, scope, 0))})
}

func (m *module) untypedBody(body *hclsyntax.Body, scope map[string]cty.Type, reads *[]untypedRead) {
	for name, a := range body.Attributes {
		m.untypedReads(a.Expr, name, scope, reads)
	}
	for _, b := range body.Blocks {
		inner := scope
		if b.Type == "dynamic" && len(b.Labels) == 1 && b.Body.Attributes["for_each"] != nil {
			if name := dynamicIterator(b.Labels[0], m.attributesOf(b.Body)); name != "" {
				inner = map[string]cty.Type{name: m.iteratorType(b.Body.Attributes["for_each"].Expr, scope)}
				for k, t := range scope {
					if k != name {
						inner[k] = t
					}
				}
			}
		}
		m.untypedBody(b.Body, inner, reads)
	}
}

func (m *module) untypedReads(e hcl.Expression, argument string, scope map[string]cty.Type, reads *[]untypedRead) {
	native, ok := e.(hclsyntax.Expression)
	if !ok {
		return
	}
	add := func(base, name string, at hcl.Range) {
		*reads = append(*reads, untypedRead{base, name, argument, at})
	}
	_ = hclsyntax.VisitAll(native, func(n hclsyntax.Node) hcl.Diagnostics {
		switch x := n.(type) {
		case *hclsyntax.ScopeTraversalExpr:
			root := x.Traversal.RootName()
			if _, bound := scope[root]; !bound && root != "var" {
				return nil
			}
			t, steps := m.exactRoot(x.Traversal, scope)
			done := len(x.Traversal) - len(steps)
			for i, step := range steps {
				if a, ok := step.(hcl.TraverseAttr); ok && t == cty.DynamicPseudoType && done+i > 1 {
					add(traversalPath(x.Traversal[:done+i]), a.Name, a.SrcRange)
				}
				t = traversedType(t, hcl.Traversal{step})
			}
		case *hclsyntax.FunctionCallExpr:
			if strings.TrimPrefix(x.Name, "core::") != "lookup" || len(x.Args) < 2 {
				return nil
			}
			path, key := attrPath(x.Args[0]), literal(x.Args[1])
			root, _, _ := strings.Cut(path, ".")
			if _, bound := scope[root]; path == "" || !bound && root != "var" || key == nil || key.Val.Type() != cty.String {
				return nil
			}
			if m.exactType(x.Args[0], scope, 0) == cty.DynamicPseudoType {
				add(path, key.Val.AsString(), x.Args[1].Range())
			}
		}
		return nil
	})
}

// spelled counts a word in the files that were read.
func (m *module) spelled(word string) (n int) {
	for _, src := range m.sources {
		for {
			i := bytes.Index(src, []byte(word))
			if i < 0 {
				break
			}
			end := i + len(word)
			if (i == 0 || !wordByte(src[i-1])) && (end == len(src) || !wordByte(src[end])) {
				n++
			}
			src = src[end:]
		}
	}
	return n
}

func wordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// misspells reports whether one letter is missing, added, wrong or swapped with
// the next one. Plurals, numbers and underscores are differences on purpose.
func misspells(a, b string) bool {
	if len(a) < 4 || len(b) < 4 || plainWord(a) == plainWord(b) {
		return false
	}
	start := 0
	for start < min(len(a), len(b)) && a[start] == b[start] {
		start++
	}
	a, b = a[start:], b[start:]
	for a != "" && b != "" && a[len(a)-1] == b[len(b)-1] {
		a, b = a[:len(a)-1], b[:len(b)-1]
	}
	return len(a) <= 1 && len(b) <= 1 || len(a) == 2 && len(b) == 2 && a[0] == b[1] && a[1] == b[0]
}

func plainWord(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '_' || r >= '0' && r <= '9' {
			return -1
		}
		return r
	}, s)
	return strings.TrimRight(s, "sd")
}

// readsUnguarded reports whether content uses an attribute of the iterator where
// it has to exist. Nothing else in it can fail for lack of a type.
func (m *module) readsUnguarded(body hcl.Body, iterator string) bool {
	native, ok := body.(*hclsyntax.Body)
	if !ok {
		return true
	}
	w := &unguardedReads{iterator: iterator}
	_ = hclsyntax.Walk(native, w)
	return w.found
}

type unguardedReads struct {
	iterator string
	guards   int
	found    bool
}

func guards(n hclsyntax.Node) bool {
	x, ok := n.(*hclsyntax.FunctionCallExpr)
	name := ""
	if ok {
		name = strings.TrimPrefix(x.Name, "core::")
	}
	return name == "try" || name == "can"
}

func (w *unguardedReads) Enter(n hclsyntax.Node) hcl.Diagnostics {
	if guards(n) {
		w.guards++
	}
	if w.guards > 0 {
		return nil
	}
	switch x := n.(type) {
	case *hclsyntax.ScopeTraversalExpr:
		w.found = w.found || x.Traversal.RootName() == w.iterator && len(x.Traversal) > 2
	case *hclsyntax.IndexExpr, *hclsyntax.SplatExpr, *hclsyntax.RelativeTraversalExpr:
		for _, tr := range x.(hclsyntax.Expression).Variables() {
			w.found = w.found || tr.RootName() == w.iterator
		}
	case *hclsyntax.FunctionCallExpr:
		if strings.TrimPrefix(x.Name, "core::") == "lookup" && len(x.Args) == 2 {
			for _, tr := range x.Args[0].Variables() {
				w.found = w.found || tr.RootName() == w.iterator
			}
		}
	}
	return nil
}

func (w *unguardedReads) Exit(n hclsyntax.Node) hcl.Diagnostics {
	if guards(n) {
		w.guards--
	}
	return nil
}
