package analysis

import (
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

// checkFlow reports comparisons that cannot be true and lookups that fail for
// an input value its own validation permits.
func (m *module) checkFlow(e hcl.Expression, ctx *hcl.EvalContext) {
	native, ok := e.(hclsyntax.Expression)
	if !ok {
		return
	}
	hclsyntax.Walk(native, &flowWalker{m: m, ctx: ctx})
}

type flowWalker struct {
	m   *module
	ctx *hcl.EvalContext
	// guards counts enclosing expressions that can skip or recover from a
	// failing operand.
	guards int
	// loops holds the for expressions whose variables are in scope.
	loops, outer []*hclsyntax.ForExpr
}

func flowGuard(n hclsyntax.Node) bool {
	switch x := n.(type) {
	case *hclsyntax.ConditionalExpr:
		return true
	case *hclsyntax.ForExpr:
		return x.CondExpr != nil
	case *hclsyntax.BinaryOpExpr:
		return x.Op == hclsyntax.OpLogicalAnd || x.Op == hclsyntax.OpLogicalOr
	case *hclsyntax.FunctionCallExpr:
		name := strings.TrimPrefix(x.Name, "core::")
		return name == "try" || name == "can"
	}
	return false
}

func (w *flowWalker) Enter(n hclsyntax.Node) hcl.Diagnostics {
	switch x := n.(type) {
	case *hclsyntax.ForExpr:
		w.outer = append(w.outer, x)
	case hclsyntax.ChildScope:
		w.loops = append(w.loops, w.outer[len(w.outer)-1])
	case *hclsyntax.BinaryOpExpr:
		if x.Op == hclsyntax.OpEqual || x.Op == hclsyntax.OpNotEqual {
			if !w.m.compareTypes(x, x.LHS, x.RHS, w.loops) && !w.m.compareTypes(x, x.RHS, x.LHS, w.loops) &&
				!w.m.compareChoices(x, x.LHS, x.RHS) {
				w.m.compareChoices(x, x.RHS, x.LHS)
			}
		}
	case *hclsyntax.IndexExpr:
		if w.guards == 0 {
			w.m.checkKeyCoverage(x, w.ctx)
		}
	case *hclsyntax.ScopeTraversalExpr:
		if w.guards == 0 {
			w.m.checkOptionalUse(x)
		}
	}
	if flowGuard(n) {
		w.guards++
	}
	return nil
}

func (w *flowWalker) Exit(n hclsyntax.Node) hcl.Diagnostics {
	if flowGuard(n) {
		w.guards--
	}
	switch n.(type) {
	case *hclsyntax.ForExpr:
		w.outer = w.outer[:len(w.outer)-1]
	case hclsyntax.ChildScope:
		w.loops = w.loops[:len(w.loops)-1]
	}
	return nil
}

func (m *module) comparison(x *hclsyntax.BinaryOpExpr, details provider.Details, reason string) {
	result := "false"
	if x.Op == hclsyntax.OpNotEqual {
		result = "true"
	}
	m.addDetails(details, "TFCK_COMPARE", "warning", reason+", so this comparison is always "+result, x.Range())
}

// compareTypes handles an input with a declared type against a constant.
// Terraform does not convert the operands of an equality operator, so [] is
// never equal to a list. A constant is not null, and only two nulls of
// different types are equal.
func (m *module) compareTypes(x *hclsyntax.BinaryOpExpr, input, constant hclsyntax.Expression, loops []*hclsyntax.ForExpr) bool {
	want := m.declaredType(input, loops, 0)
	if want == cty.NilType || want.HasDynamicTypes() {
		return false
	}
	var got cty.Type
	empty := false
	switch c := unparen(constant).(type) {
	case *hclsyntax.TupleConsExpr:
		got, empty = cty.EmptyTuple, len(c.Exprs) == 0
	case *hclsyntax.ObjectConsExpr:
		got, empty = cty.EmptyObject, len(c.Items) == 0
	case *hclsyntax.LiteralValueExpr:
		if c.Val.IsNull() {
			return false
		}
		got = c.Val.Type()
	case *hclsyntax.TemplateExpr:
		got = cty.String
	default:
		return false
	}
	// An empty object differs from an object type with attributes.
	hollow := empty && got.IsObjectType() && want.IsObjectType() && len(want.AttributeTypes()) > 0
	if !hollow && (got.IsTupleType() && want.IsTupleType() || got.IsObjectType() && want.IsObjectType()) || got.Equals(want) {
		return false
	}
	details := provider.Details{Expected: provider.TypeName(want), Actual: provider.TypeName(got)}
	switch {
	case got.IsTupleType():
		details.Actual = "tuple"
	case got.IsObjectType():
		details.Actual = "object"
	}
	if path := attrPath(input); empty && path != "" && want.IsCollectionType() {
		op := " == 0"
		if x.Op == hclsyntax.OpNotEqual {
			op = " > 0"
		}
		details.Suggestion = "length(" + path + ")" + op
	}
	m.comparison(x, details, "The operands have different types")
	return true
}

// declaredType resolves the type of a reference only through type constraints:
// inputs, their attributes, local aliases, and elements of declared collections
// bound by each or a for expression. Unlike exactType it never approximates a
// tuple or an object as a collection, which matters for equality.
func (m *module) declaredType(e hcl.Expression, loops []*hclsyntax.ForExpr, depth int) cty.Type {
	tr, ok := unparen(e).(*hclsyntax.ScopeTraversalExpr)
	if !ok || depth > 24 {
		return cty.NilType
	}
	root, steps := tr.Traversal.RootName(), tr.Traversal[1:]
	for i := len(loops) - 1; i >= 0; i-- {
		switch root {
		case loops[i].ValVar:
			return declaredStep(m.declaredElement(loops[i].CollExpr, loops[:i], depth+1), steps)
		case loops[i].KeyVar:
			return cty.NilType
		}
	}
	if len(steps) == 0 {
		return cty.NilType
	}
	name := traversalName(steps[0])
	switch root {
	case "var":
		if d := m.items["var."+name]; d != nil && !d.invalid && d.exact != cty.NilType {
			return declaredStep(d.exact, steps[1:])
		}
	case "local":
		if d := m.items["local."+name]; d != nil && !d.invalid && d.expr != nil {
			return declaredStep(m.declaredType(d.expr, nil, depth+1), steps[1:])
		}
	case "each":
		if name == "value" && m.current != nil && m.current.block != nil {
			if a := m.attributesOf(m.current.block.Body)["for_each"]; a != nil {
				return declaredStep(m.declaredElement(a.Expr, nil, depth+1), steps[1:])
			}
		}
	}
	return cty.NilType
}

// declaredElement returns the element type of a collection expression.
func (m *module) declaredElement(e hcl.Expression, loops []*hclsyntax.ForExpr, depth int) cty.Type {
	if depth > 24 {
		return cty.NilType
	}
	switch x := unparen(e).(type) {
	case *hclsyntax.ForExpr:
		if x.Group {
			return cty.NilType
		}
		return m.declaredType(x.ValExpr, append(loops[:len(loops):len(loops)], x), depth+1)
	case *hclsyntax.FunctionCallExpr:
		switch strings.TrimPrefix(x.Name, "core::") {
		case "values", "tomap", "tolist", "toset":
			if len(x.Args) == 1 && !x.ExpandFinal {
				return m.declaredElement(x.Args[0], loops, depth+1)
			}
		}
	case *hclsyntax.ScopeTraversalExpr:
		if t := m.declaredType(x, loops, depth+1); t != cty.NilType {
			if t.IsCollectionType() {
				return t.ElementType()
			}
			return cty.NilType
		}
		if path := attrPath(x); strings.HasPrefix(path, "local.") {
			if d := m.items[path]; d != nil && !d.invalid && d.expr != nil {
				return m.declaredElement(d.expr, nil, depth+1)
			}
		}
	}
	return cty.NilType
}

func declaredStep(t cty.Type, steps hcl.Traversal) cty.Type {
	for _, step := range steps {
		name := traversalName(step)
		switch {
		case t == cty.NilType:
			return t
		case name != "" && t.IsObjectType() && t.HasAttribute(name):
			t = t.AttributeType(name)
		case t.IsMapType() || t.IsListType():
			t = t.ElementType()
		default:
			return cty.NilType
		}
	}
	return t
}

// compareChoices handles a string constant that the validation of the input
// does not permit.
func (m *module) compareChoices(x *hclsyntax.BinaryOpExpr, input, constant hclsyntax.Expression) bool {
	text, ok := unparen(constant).(*hclsyntax.TemplateExpr)
	if !ok || !text.IsStringLiteral() {
		return false
	}
	domain := m.refine(unparen(input))
	if len(domain.choices) == 0 {
		return false
	}
	v, _ := text.Value(nil)
	name := v.AsString()
	if _, allowed := domain.choices[name]; allowed {
		return false
	}
	// The validation of the input itself is not a use of the input.
	if within(x.Range(), m.items[domain.path].block) {
		return false
	}
	m.comparison(x, choiceDetails(name, domain), "The validation of "+domain.path+" does not permit this value")
	return true
}

func within(r hcl.Range, b *hcl.Block) bool {
	body, ok := b.Body.(*hclsyntax.Body)
	return ok && r.Filename == body.SrcRange.Filename && body.SrcRange.Start.Byte <= r.Start.Byte && r.End.Byte <= body.SrcRange.End.Byte
}

func choiceDetails(name string, domain scalarDomain) provider.Details {
	choices := sorted(domain.choices)
	details := provider.Details{Actual: provider.Display(cty.StringVal(name))}
	details.Suggestion, details.AmbiguousSuggestion = provider.ClosestMatch(name, choices)
	shown := choices[:min(len(choices), 8)]
	for i, c := range shown {
		shown[i] = provider.Display(cty.StringVal(c))
	}
	details.Expected = strings.Join(shown, ", ")
	return details
}

// checkKeyCoverage reports the first permitted input value without an entry.
func (m *module) checkKeyCoverage(x *hclsyntax.IndexExpr, ctx *hcl.EvalContext) {
	domain := m.refine(unparen(x.Key))
	if len(domain.choices) == 0 {
		return
	}
	v, ds := x.Collection.Value(ctx)
	if ds.HasErrors() || v.IsMarked() || !v.IsKnown() || v.IsNull() || !v.Type().IsObjectType() && !v.Type().IsMapType() {
		return
	}
	for _, choice := range sorted(domain.choices) {
		if v.Type().IsObjectType() && v.Type().HasAttribute(choice) || v.Type().IsMapType() && v.HasIndex(cty.StringVal(choice)).True() {
			continue
		}
		m.possible++
		m.addDetails(provider.Details{Actual: provider.Display(cty.StringVal(choice))}, "TFCK_KEY_COVERAGE", "warning",
			"The validation of "+domain.path+" permits a value that has no entry in this collection", x.Key.Range(), domain.choices[choice])
		m.possible--
		return
	}
}

// checkOptionalUse reports an attribute read from an optional object that has
// no default: the read fails for every caller that omits the object. A block
// with instances or dynamic content can depend on the same condition through
// any path, so only expressions that Terraform always evaluates are reported.
func (m *module) checkOptionalUse(x *hclsyntax.ScopeTraversalExpr) {
	if len(x.Traversal) < 4 || x.Traversal.RootName() != "var" {
		return
	}
	name := traversalName(x.Traversal[1])
	d := m.items["var."+name]
	if d == nil || d.block == nil || d.origin != "symbolic_input" || d.invalid || d.optional == cty.NilType || m.conditionalBlock(x.Range()) {
		return
	}
	t, defaults := d.optional, d.defaults
	for i, step := range x.Traversal[2 : len(x.Traversal)-1] {
		attr := traversalName(step)
		if attr == "" || !t.IsObjectType() || !t.HasAttribute(attr) {
			return
		}
		optional := t.AttributeOptional(attr)
		t = t.AttributeType(attr)
		if defaults != nil {
			if value, ok := defaults.DefaultValues[attr]; ok && !value.IsNull() {
				optional = false
			}
			defaults = defaults.Children[attr]
		}
		if !optional {
			continue
		}
		path := traversalPath(x.Traversal[:3+i])
		for _, v := range m.blocksOf(d.block.Body, "validation") {
			if cond := m.attributesOf(v.Body)["condition"]; cond != nil && mentions(cond.Expr, path) {
				return // The input's own contract may exclude null.
			}
		}
		m.possible++
		m.addDetails(provider.Details{Expected: "a non-null object", Actual: "null when omitted"}, "TFCK_OPTIONAL_USE", "warning",
			path+" is optional and has no default. Reading an attribute of it fails for callers that omit it.", x.Range())
		m.possible--
		return
	}
}

func traversalPath(tr hcl.Traversal) string {
	names := []string{tr.RootName()}
	for _, step := range tr[1:] {
		names = append(names, traversalName(step))
	}
	return strings.Join(names, ".")
}

func mentions(e hcl.Expression, path string) bool {
	for _, tr := range e.Variables() {
		if got := traversalPath(tr); got == path || strings.HasPrefix(got, path+".") {
			return true
		}
	}
	return false
}

// conditionalBlock reports whether the expression belongs to a block that may
// have no instance, or to dynamic content.
func (m *module) conditionalBlock(r hcl.Range) bool {
	if m.current == nil || m.current.block == nil {
		return false
	}
	body, ok := m.current.block.Body.(*hclsyntax.Body)
	if !ok || body.Attributes["count"] != nil || body.Attributes["for_each"] != nil {
		return true
	}
	var dynamic func(*hclsyntax.Body) bool
	dynamic = func(body *hclsyntax.Body) bool {
		for _, b := range body.Blocks {
			if b.Range().Overlaps(r) && (b.Type == "dynamic" || dynamic(b.Body)) {
				return true
			}
		}
		return false
	}
	return dynamic(body)
}

// checkDefault evaluates the validations of an input with its own default.
func (m *module) checkDefault(b *hcl.Block, name string, value cty.Value, at hcl.Range) {
	if !value.IsKnown() || value.ContainsMarked() {
		return
	}
	for _, v := range m.blocksOf(b.Body, "validation") {
		cond := m.attributesOf(v.Body)["condition"]
		if cond == nil {
			continue
		}
		ctx := m.context(cond.Expr, bindings{"var": cty.ObjectVal(bindings{name: value})})
		result, ds := cond.Expr.Value(ctx)
		if ds.HasErrors() || result.IsMarked() || result.Type() != cty.Bool || !result.IsKnown() || result.IsNull() || result.True() {
			continue
		}
		m.add("TFCK_DEFAULT_INVALID", "warning", "The default does not satisfy the validation of this input. Every plan that omits the input fails.", at, cond.Expr.Range())
		return
	}
}
