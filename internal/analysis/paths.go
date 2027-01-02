package analysis

import (
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

// A pathCondition must hold for a value to arrive: the condition of an arm, or
// the count or for_each of what uses the value.
type pathCondition struct {
	m       *module
	owner   *decl // Whose each.value the expression reads.
	e       hcl.Expression
	want    bool
	expands bool // e is a count or for_each. It holds if there are instances.
}

// A supposition fixes one thing that is open: the value of an input, or the
// answer of a condition that several places ask in the same words.
type supposition struct {
	m      *module
	input  string // Without var.
	value  cty.Value
	asked  string
	answer bool
}

// maxPathSteps bounds the expressions read for one path.
const maxPathSteps = 2000

type pathReader struct {
	supposition
	steps int
}

// impossible reports whether conditions certainly contradict each other. One
// input or one repeated condition has to settle it: then some condition fails
// for each of its values.
func impossible(path []pathCondition) bool {
	if len(path) == 0 || fails(path, supposition{}) {
		return len(path) > 0
	}
	steps := maxPathSteps
	tried := map[string]bool{}
	for _, c := range path {
		var found []supposition
		c.m.suppositions(c.owner, c.e, &found, &steps)
		for _, s := range found {
			if s.asked != "" {
				if tried[s.asked] {
					continue
				}
				tried[s.asked] = true
				yes, no := s, s
				yes.answer = true
				if fails(path, yes) && fails(path, no) {
					return true
				}
				continue
			}
			key := s.m.prefix + "\x00" + s.input
			if tried[key] {
				continue
			}
			tried[key] = true
			values := s.m.permitted(s.input)
			if len(values) > 0 && !slices.ContainsFunc(values, func(v cty.Value) bool {
				s.value = v
				return !fails(path, s)
			}) {
				return true
			}
		}
	}
	return false
}

// fails reports whether a supposition certainly breaks a condition.
func fails(path []pathCondition, s supposition) bool {
	r := pathReader{s, maxPathSteps}
	return slices.ContainsFunc(path, func(c pathCondition) bool {
		if c.expands {
			some, ok := r.expands(c.m, c.owner, c.e)
			return ok && some != c.want
		}
		holds, ok := r.holds(c.m, c.owner, c.e)
		return ok && holds != c.want
	})
}

// behind follows an input to what the call passes, and a local to its value.
func (m *module) behind(tr hcl.Traversal) (*module, *decl, hcl.Expression) {
	if len(tr) < 2 {
		return nil, nil, nil
	}
	d := m.items[referenceKey(tr)]
	switch {
	case d == nil:
	case tr.RootName() == "local" && d.expr != nil:
		return m, nil, d.expr
	case tr.RootName() == "var" && m.parent != nil && !d.nonNull:
		if in := m.inputs[traversalName(tr[1])]; in.expr != nil {
			return m.parent, m.caller, in.expr
		}
	}
	return nil, nil, nil
}

// holds answers a condition as far as the supposition and constants settle it.
func (r *pathReader) holds(m *module, owner *decl, e hcl.Expression) (answer, ok bool) {
	if r.steps--; r.steps < 0 {
		return false, false
	}
	e = unparen(e)
	if r.asked != "" && m.asks(owner, e) == r.asked {
		return r.answer, true
	}
	switch x := e.(type) {
	case *hclsyntax.UnaryOpExpr:
		if x.Op == hclsyntax.OpLogicalNot {
			answer, ok = r.holds(m, owner, x.Val)
			return !answer, ok
		}
	case *hclsyntax.BinaryOpExpr:
		if x.Op == hclsyntax.OpLogicalAnd || x.Op == hclsyntax.OpLogicalOr {
			settles := x.Op == hclsyntax.OpLogicalOr
			a, aok := r.holds(m, owner, x.LHS)
			b, bok := r.holds(m, owner, x.RHS)
			if aok && a == settles || bok && b == settles {
				return settles, true
			}
			return !settles, aok && bok
		}
	case *hclsyntax.ConditionalExpr:
		if arm := r.arm(m, owner, x); arm != nil {
			return r.holds(m, owner, arm)
		}
		return false, false
	case *hclsyntax.ScopeTraversalExpr:
		if len(x.Traversal) == 2 {
			if from, by, source := m.behind(x.Traversal); source != nil {
				return r.holds(from, by, source)
			}
		}
	}
	v, err := convert.Convert(r.under(m, owner, e), cty.Bool)
	if err != nil || !v.IsKnown() || v.IsNull() {
		return false, false
	}
	return v.True(), true
}

func (r *pathReader) arm(m *module, owner *decl, x *hclsyntax.ConditionalExpr) hcl.Expression {
	answer, ok := r.holds(m, owner, x.Condition)
	switch {
	case !ok:
		return nil
	case answer:
		return x.TrueResult
	}
	return x.FalseResult
}

// expands answers whether a count or for_each has instances.
func (r *pathReader) expands(m *module, owner *decl, e hcl.Expression) (some, ok bool) {
	if r.steps--; r.steps < 0 {
		return false, false
	}
	e = unparen(e)
	switch x := e.(type) {
	case *hclsyntax.ConditionalExpr:
		if arm := r.arm(m, owner, x); arm != nil {
			return r.expands(m, owner, arm)
		}
		a, aok := r.expands(m, owner, x.TrueResult)
		b, bok := r.expands(m, owner, x.FalseResult)
		return a, aok && bok && a == b
	case *hclsyntax.ScopeTraversalExpr:
		if len(x.Traversal) == 2 {
			if from, by, source := m.behind(x.Traversal); source != nil {
				return r.expands(from, by, source)
			}
		}
	}
	v := r.under(m, owner, e)
	switch {
	case !v.IsKnown() || v.IsNull():
		return false, false
	case v.Type() == cty.Number:
		return v.AsBigFloat().Sign() > 0, true
	case v.CanIterateElements():
		return v.LengthInt() > 0, true
	}
	return false, false
}

// under evaluates an expression under the supposition. Everything else that is
// not constant is unknown.
func (r *pathReader) under(m *module, owner *decl, e hcl.Expression) cty.Value {
	if r.steps--; r.steps < 0 {
		return cty.DynamicVal
	}
	scope := bindings{}
	inner := map[string]map[string]cty.Value{"var": {}, "local": {}}
	for _, tr := range m.syntaxOf(e).variables {
		root := tr.RootName()
		if root == "path" || root == "terraform" {
			continue
		}
		names, known := inner[root]
		if !known || len(tr) < 2 {
			scope[root] = cty.DynamicVal
			continue
		}
		name := traversalName(tr[1])
		if name == "" {
			return cty.DynamicVal
		}
		if _, done := names[name]; done {
			continue
		}
		names[name] = cty.DynamicVal
		if root == "var" && r.m == m && r.input == name {
			names[name] = r.supposition.value
		} else if from, by, source := m.behind(tr); source != nil && (root == "local" || m.untyped(name)) {
			names[name] = r.under(from, by, source)
		}
	}
	for root, names := range inner {
		if len(names) > 0 {
			scope[root] = cty.ObjectVal(names)
		}
	}
	v, ds := e.Value(m.context(e, scope))
	if ds.HasErrors() {
		return cty.DynamicVal
	}
	v, _ = v.UnmarkDeep()
	return v
}

// untyped reports whether an input takes a value without converting it.
func (m *module) untyped(name string) bool {
	d := m.items["var."+name]
	if d == nil || d.block == nil {
		return false
	}
	t := m.attributesOf(d.block.Body)["type"]
	return t == nil || hcl.ExprAsKeyword(t.Expr) == "any"
}

// suppositions lists what may settle a condition.
func (m *module) suppositions(owner *decl, e hcl.Expression, out *[]supposition, steps *int) {
	if *steps--; *steps < 0 {
		return
	}
	e = unparen(e)
	switch x := e.(type) {
	case *hclsyntax.UnaryOpExpr:
		m.suppositions(owner, x.Val, out, steps)
		return
	case *hclsyntax.BinaryOpExpr:
		if x.Op == hclsyntax.OpLogicalAnd || x.Op == hclsyntax.OpLogicalOr {
			m.suppositions(owner, x.LHS, out, steps)
			m.suppositions(owner, x.RHS, out, steps)
			return
		}
	case *hclsyntax.ConditionalExpr:
		for _, part := range []hcl.Expression{x.Condition, x.TrueResult, x.FalseResult} {
			m.suppositions(owner, part, out, steps)
		}
		return
	}
	vars := m.syntaxOf(e).variables
	if asked := m.asks(owner, e); asked != "" {
		*out = append(*out, supposition{asked: asked})
	}
	for _, tr := range vars {
		if from, by, source := m.behind(tr); source != nil {
			from.suppositions(by, source, out, steps)
		} else if _, set := m.inputs[traversalName(tr[min(1, len(tr)-1)])]; tr.RootName() == "var" && !set && len(tr) > 1 {
			*out = append(*out, supposition{m: m, input: traversalName(tr[1])})
		}
	}
}

// asks writes a condition with the names that the callers use, so that the same
// question has the same text in each module. It is empty if that is not certain.
func (m *module) asks(owner *decl, e hcl.Expression) string {
	node, ok := e.(hclsyntax.Expression)
	src := m.sources[e.Range().Filename]
	if !ok || !e.Range().CanSliceBytes(src) {
		return ""
	}
	switch node.(type) {
	case *hclsyntax.LiteralValueExpr, *hclsyntax.ObjectConsExpr, *hclsyntax.TupleConsExpr, *hclsyntax.TemplateExpr:
		return ""
	}
	vars := slices.Clone(m.syntaxOf(e).variables)
	if len(vars) == 0 {
		return ""
	}
	slices.SortFunc(vars, func(a, b hcl.Traversal) int { return a.SourceRange().Start.Byte - b.SourceRange().Start.Byte })
	var out strings.Builder
	at := e.Range().Start.Byte
	for _, tr := range vars {
		name := m.originName(owner, tr, 8)
		r := tr.SourceRange()
		if name == "" || r.Start.Byte < at || r.End.Byte > len(src) {
			return ""
		}
		out.Write(src[at:r.Start.Byte])
		out.WriteString(name)
		at = r.End.Byte
	}
	out.Write(src[at:e.Range().End.Byte])
	return out.String()
}

// originName names what a reference reads where it first has a name.
func (m *module) originName(owner *decl, tr hcl.Traversal, depth int) string {
	steps, ok := traversalSteps(tr[1:])
	if !ok || depth == 0 {
		return ""
	}
	root := tr.RootName()
	if root == "each" {
		if owner == nil {
			return ""
		}
		return "<" + m.prefix + owner.pos.String() + " each." + strings.Join(steps, ".") + ">"
	}
	if m.items[referenceKey(tr)] == nil {
		return "" // Such as an iterator.
	}
	if from, by, source := m.behind(tr); source != nil && (root == "local" || m.untyped(steps[0])) {
		if ref, isRef := unparen(source).(*hclsyntax.ScopeTraversalExpr); isRef {
			return from.originName(by, append(slices.Clone(ref.Traversal), tr[2:]...), depth-1)
		}
	}
	return "<" + m.prefix + root + "." + strings.Join(steps, ".") + ">"
}

// existence lists the conditions under which the current declaration, and the
// module calls around it, have instances.
func (m *module) existence(blocks []hcl.Expression) []pathCondition {
	var out []pathCondition
	d := m.current
	for _, e := range blocks {
		out = append(out, pathCondition{m, d, e, true, true})
	}
	for p := m; p != nil && d != nil && d.block != nil; p, d = p.parent, p.caller {
		if p == m && m.expanding {
			continue // This is the expression that decides.
		}
		attrs := p.attributesOf(d.block.Body)
		for _, name := range []string{"count", "for_each"} {
			if a := attrs[name]; a != nil {
				out = append(out, pathCondition{p, d, a.Expr, true, true})
			}
		}
		if d.block.Type != "resource" && d.block.Type != "data" {
			continue
		}
		// Terraform reports a failed precondition instead of reading the arguments.
		for _, lifecycle := range p.blocksOf(d.block.Body, "lifecycle") {
			for _, b := range p.blocksOf(lifecycle.Body, "precondition") {
				if a := p.attributesOf(b.Body)["condition"]; a != nil {
					out = append(out, pathCondition{p, d, a.Expr, true, false})
				}
			}
		}
	}
	return out
}
