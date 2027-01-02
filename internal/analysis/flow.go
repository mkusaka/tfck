package analysis

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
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
	}
	if w.guards == 0 {
		w.unguarded(n)
	}
	if flowGuard(n) {
		w.guards++
	}
	return nil
}

// unguarded checks an expression that is evaluated whenever the whole is.
func (w *flowWalker) unguarded(n hclsyntax.Node) {
	operands := func(es ...hclsyntax.Expression) {
		for _, e := range es {
			if x, ok := unparen(e).(*hclsyntax.ScopeTraversalExpr); ok {
				w.m.checkOptionalUse(x, w.loops, true)
			}
		}
	}
	switch x := n.(type) {
	case *hclsyntax.IndexExpr:
		w.m.checkKeyCoverage(x, w.ctx)
		operands(x.Collection, x.Key)
	case *hclsyntax.RelativeTraversalExpr:
		w.m.checkEntryAttributes(x, w.ctx)
	case *hclsyntax.ScopeTraversalExpr:
		w.m.checkOptionalUse(x, w.loops, false)
	case *hclsyntax.TemplateExpr:
		operands(x.Parts...)
	case *hclsyntax.UnaryOpExpr:
		operands(x.Val)
	case *hclsyntax.ConditionalExpr:
		operands(x.Condition)
	case *hclsyntax.ForExpr:
		operands(x.CollExpr)
	case *hclsyntax.BinaryOpExpr:
		switch x.Op {
		case hclsyntax.OpEqual, hclsyntax.OpNotEqual:
		case hclsyntax.OpLogicalAnd, hclsyntax.OpLogicalOr:
			operands(x.LHS)
		default:
			operands(x.LHS, x.RHS)
		}
	case *hclsyntax.FunctionCallExpr:
		if !x.ExpandFinal {
			operands(nonNullArguments(x)...)
			w.m.checkFormat(x, w.ctx)
		}
	}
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
	for i, loop := range slices.Backward(loops) {
		switch root {
		case loop.ValVar:
			return declaredStep(m.declaredElement(loop.CollExpr, loops[:i], depth+1), steps)
		case loop.KeyVar:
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
		return m.declaredType(x.ValExpr, append(slices.Clip(loops), x), depth+1)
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
	if m.within(x.Range(), m.items[domain.path].block) {
		return false
	}
	m.comparison(x, choiceDetails(name, domain), "The validation of "+domain.path+" does not permit this value")
	return true
}

func (m *module) within(r hcl.Range, b *hcl.Block) bool {
	body, ok := b.Body.(*hclsyntax.Body)
	if !ok { // JSON blocks have no range of their own.
		return m.current != nil && m.current.block == b
	}
	return r.Filename == body.SrcRange.Filename && body.SrcRange.Start.Byte <= r.Start.Byte && r.End.Byte <= body.SrcRange.End.Byte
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
	path := m.existence(m.blockGates)
	for _, choice := range sorted(domain.choices) {
		if hasEntry(v, choice) || fails(path, supposition{m: m, input: strings.TrimPrefix(domain.path, "var."), value: cty.StringVal(choice)}) {
			continue
		}
		m.possible++
		m.addDetails(provider.Details{Actual: provider.Display(cty.StringVal(choice))}, "TFCK_KEY_COVERAGE", "warning",
			"The validation of "+domain.path+" permits a value that has no entry in this collection", x.Key.Range(), domain.choices[choice])
		m.possible--
		return
	}
}

// checkEntryAttributes handles collection[key].attribute, where the key is an
// input and only some entries have the attribute, and lookup(..., {}).attribute.
func (m *module) checkEntryAttributes(x *hclsyntax.RelativeTraversalExpr, ctx *hcl.EvalContext) {
	if m.conditionalBlock(x.Range()) {
		return
	}
	switch source := unparen(x.Source).(type) {
	case *hclsyntax.IndexExpr:
		key := unparen(source.Key)
		if !strings.HasPrefix(attrPath(key), "var.") {
			return // Other keys often come from the entries that fit.
		}
		if v, _ := key.Value(ctx); v.IsKnown() {
			return
		}
		v, ds := source.Collection.Value(ctx)
		if ds.HasErrors() || v.IsMarked() || !v.IsKnown() || v.IsNull() || !v.Type().IsObjectType() {
			return
		}
		choices := m.refine(key).choices
		var missing []string
		name, found := "", false
		for _, entry := range sorted(v.Type().AttributeTypes()) {
			if _, permitted := choices[entry]; len(choices) > 0 && !permitted {
				continue
			}
			if gone := missingAttribute(v.GetAttr(entry), x.Traversal); gone != "" {
				missing, name = append(missing, entry), gone
			} else {
				found = true
			}
		}
		if len(missing) == 0 || !found {
			return
		}
		m.possible++
		m.addDetails(provider.Details{Actual: strings.Join(missing[:min(len(missing), 8)], ", ")}, "TFCK_KEY_COVERAGE", "warning",
			"Not every entry of this collection has the attribute "+name+", so some values of "+attrPath(key)+" fail", x.Range())
		m.possible--
	case *hclsyntax.FunctionCallExpr:
		if strings.TrimPrefix(source.Name, "core::") != "lookup" || len(source.Args) != 3 || source.ExpandFinal {
			return
		}
		if v, _ := source.Args[1].Value(ctx); v.IsKnown() {
			return
		}
		fallback, ds := source.Args[2].Value(ctx)
		if ds.HasErrors() {
			return
		}
		if choices := m.refine(unparen(source.Args[1])).choices; len(choices) > 0 {
			v, ds := source.Args[0].Value(ctx)
			if !ds.HasErrors() && !v.IsMarked() && v.IsKnown() && !v.IsNull() && !slices.ContainsFunc(sorted(choices), func(key string) bool { return !hasEntry(v, key) }) {
				return // The validation permits only keys that are there.
			}
		}
		if name := missingAttribute(fallback, x.Traversal); name != "" {
			m.possible++
			m.add("TFCK_KEY_COVERAGE", "warning", "The default of lookup has no attribute "+name+", so this fails whenever the key is missing", x.Range(), source.Args[2].Range())
			m.possible--
		}
	}
}

func hasEntry(v cty.Value, key string) bool {
	return v.Type().IsObjectType() && v.Type().HasAttribute(key) || v.Type().IsMapType() && v.HasIndex(cty.StringVal(key)).True()
}

func missingAttribute(v cty.Value, steps hcl.Traversal) string {
	for _, step := range steps {
		name := traversalName(step)
		if name == "" || v.IsMarked() || !v.IsKnown() || v.IsNull() || !v.Type().IsObjectType() {
			return ""
		}
		if !v.Type().HasAttribute(name) {
			return name
		}
		v = v.GetAttr(name)
	}
	return ""
}

// optionalContract is the declared type of a value with its optional
// attributes. input names the variable, and path the value itself.
type optionalContract struct {
	t        cty.Type
	defaults *typeexpr.Defaults
	input    *decl
	path     string
}

func (c optionalContract) element() optionalContract {
	if c.input == nil || !c.t.IsCollectionType() {
		return optionalContract{}
	}
	c.t = c.t.ElementType()
	if c.defaults != nil {
		c.defaults = c.defaults.Children[""]
	}
	return c
}

// contract follows a reference to an input: directly, as each.value, or as a
// variable of a for expression over all elements.
func (m *module) contract(tr hcl.Traversal, loops []*hclsyntax.ForExpr, depth int) (out optionalContract, steps hcl.Traversal) {
	if len(tr) < 2 && len(loops) == 0 || depth > 8 {
		return out, nil
	}
	whole := func(e hcl.Expression, loops []*hclsyntax.ForExpr) optionalContract {
		x, ok := unparen(e).(*hclsyntax.ScopeTraversalExpr)
		if !ok {
			return optionalContract{}
		}
		c, steps := m.contract(x.Traversal, loops, depth+1)
		for _, step := range steps {
			if c, _, _ = c.step(step); c.input == nil {
				break
			}
		}
		return c
	}
	root := tr.RootName()
	for i, loop := range slices.Backward(loops) {
		switch root {
		case loop.ValVar:
			if out = whole(loop.CollExpr, loops[:i]).element(); out.input != nil {
				out.path = root
			}
			return out, tr[1:]
		case loop.KeyVar:
			return out, nil
		}
	}
	if len(tr) < 2 {
		return out, nil
	}
	name := traversalName(tr[1])
	switch root {
	case "var":
		if d := m.items["var."+name]; d != nil && d.block != nil && d.origin == "symbolic_input" && !d.invalid && d.optional != cty.NilType {
			out = optionalContract{d.optional, d.defaults, d, "var." + name}
		}
	case "each":
		if name == "value" && m.current != nil && m.current.block != nil {
			if a := m.attributesOf(m.current.block.Body)["for_each"]; a != nil {
				if out = whole(a.Expr, nil).element(); out.input != nil {
					out.path = "each.value"
				}
			}
		}
	}
	return out, tr[2:]
}

// step returns the contract of an attribute, and whether callers can omit it.
func (c optionalContract) step(step hcl.Traverser) (next optionalContract, name string, optional bool) {
	name = traversalName(step)
	if c.input == nil || name == "" || !c.t.IsObjectType() || !c.t.HasAttribute(name) {
		return optionalContract{}, name, false
	}
	optional = c.t.AttributeOptional(name)
	c.t = c.t.AttributeType(name)
	c.path += "." + name
	if c.defaults != nil {
		if value, ok := c.defaults.DefaultValues[name]; ok && !value.IsNull() {
			optional = false
		}
		c.defaults = c.defaults.Children[name]
	}
	return c, name, optional
}

// checkOptionalUse reports the use of an optional attribute without a default
// where null fails: an attribute read from it, or as an operand. That happens
// for every caller that omits it. A block with instances or dynamic content
// can depend on the same condition through any path, so only expressions that
// Terraform always evaluates are reported, or for each.value those that it
// evaluates for every element.
func (m *module) checkOptionalUse(x *hclsyntax.ScopeTraversalExpr, loops []*hclsyntax.ForExpr, operand bool) {
	c, steps := m.contract(x.Traversal, loops, 0)
	if c.input == nil || m.conditionalBlock(x.Range()) && (!strings.HasPrefix(c.path, "each.") || m.conditionalInstance(x.Range())) {
		return
	}
	for i, step := range steps {
		next, name, optional := c.step(step)
		if next.input == nil {
			return
		}
		c = next
		if !optional || i == len(steps)-1 && !operand {
			continue
		}
		for _, v := range m.blocksOf(c.input.block.Body, "validation") {
			if cond := m.attributesOf(v.Body)["condition"]; cond != nil && (mentions(cond.Expr, c.path) || m.names(cond.Expr, name)) {
				return // The input's own contract may exclude null.
			}
		}
		details, message := provider.Details{Expected: "a non-null value", Actual: "null when omitted"}, " is optional and has no default. This operation fails for callers that omit it."
		if i < len(steps)-1 {
			details.Expected, message = "a non-null object", " is optional and has no default. Reading an attribute of it fails for callers that omit it."
		}
		m.possible++
		m.addDetails(details, "TFCK_OPTIONAL_USE", "warning", c.path+message, x.Range())
		m.possible--
		return
	}
}

// names reports whether an expression contains a name anywhere.
func (m *module) names(e hcl.Expression, name string) bool {
	r := e.Range()
	src := m.sources[r.Filename]
	return r.End.Byte <= len(src) && strings.Contains(string(r.SliceBytes(src)), name)
}

// conditionalInstance is conditionalBlock for expressions with each.value.
func (m *module) conditionalInstance(r hcl.Range) bool {
	return m.inDynamic(r)
}

// inDynamic reports whether an expression of the current block belongs to
// dynamic content. In JSON the word alone counts, for lack of ranges.
func (m *module) inDynamic(r hcl.Range) bool {
	if body, ok := m.current.block.Body.(*hclsyntax.Body); ok {
		return inDynamic(body, r)
	}
	return bytes.Contains(m.sources[r.Filename], []byte(`"dynamic"`))
}

// nonNullArguments returns arguments for which null is an error.
func nonNullArguments(x *hclsyntax.FunctionCallExpr) []hclsyntax.Expression {
	if len(x.Args) == 0 {
		return nil
	}
	switch strings.TrimPrefix(x.Name, "core::") {
	case "join", "concat", "setunion", "split":
		return x.Args
	case "length", "keys", "values", "flatten", "distinct", "reverse", "sort", "compact", "lower", "upper", "trimspace", "contains", "lookup", "zipmap", "sum", "one", "alltrue", "anytrue":
		return x.Args[:1]
	}
	return nil
}

const formatVerbLetters = "vtbdoxXeEfgGsq%"

var formatVerb = regexp.MustCompile(`(?s)%[-+# .0-9]*(.)`)

// checkFormat compares the verbs of a constant format with the arguments, and
// compiles a constant pattern. An unknown argument otherwise hides both until
// the plan.
func (m *module) checkFormat(x *hclsyntax.FunctionCallExpr, ctx *hcl.EvalContext) {
	name := strings.TrimPrefix(x.Name, "core::")
	if name != "format" && name != "formatlist" && name != "replace" {
		return // Evaluating the call again would take long.
	}
	constant := func(i int) (string, bool) {
		if len(x.Args) <= i {
			return "", false
		}
		v, ds := x.Args[i].Value(ctx)
		if ds.HasErrors() || v.IsMarked() || !v.IsKnown() || v.IsNull() || v.Type() != cty.String {
			return "", false
		}
		return v.AsString(), true
	}
	if v, _ := x.Value(ctx); v.IsWhollyKnown() {
		return // Evaluation has reported it.
	}
	switch name {
	case "format", "formatlist":
		text, ok := constant(0)
		if !ok {
			return
		}
		verbs, ok := formatVerbs([]byte(text))
		if !ok {
			return
		}
		for _, verb := range formatVerb.FindAllStringSubmatch(text, -1) {
			if !strings.Contains(formatVerbLetters, verb[1]) {
				m.addDetails(provider.Details{Expected: "a verb such as %s, %d or %v", Actual: verb[0]}, "TFCK_EXPRESSION", "error", "Unsupported format verb", x.Args[0].Range())
				return
			}
		}
		if verbs != len(x.Args)-1 {
			m.addDetails(provider.Details{Expected: fmt.Sprint(verbs, " values"), Actual: fmt.Sprint(len(x.Args)-1, " values")}, "TFCK_EXPRESSION", "error",
				"The number of values does not match the format", x.Range())
		}
	case "replace":
		text, ok := constant(1)
		if !ok || len(text) < 2 || !strings.HasPrefix(text, "/") || !strings.HasSuffix(text, "/") {
			return
		}
		if _, err := regexp.Compile(text[1 : len(text)-1]); err != nil {
			m.add("TFCK_EXPRESSION", "error", "Invalid regular expression", x.Args[1].Range())
		}
	}
}

func traversalPath(tr hcl.Traversal) string {
	names := make([]string, 1, len(tr))
	names[0] = tr.RootName()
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
	attrs := m.attributesOf(m.current.block.Body)
	return attrs["count"] != nil || attrs["for_each"] != nil || m.inDynamic(r)
}

func inDynamic(body *hclsyntax.Body, r hcl.Range) bool {
	for _, b := range body.Blocks {
		if b.Range().Overlaps(r) && (b.Type == "dynamic" || inDynamic(b.Body, r)) {
			return true
		}
	}
	return false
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
		if ds.HasErrors() && value.IsWhollyKnown() && !slices.ContainsFunc(cond.Expr.Variables(), func(tr hcl.Traversal) bool {
			return tr.RootName() != "var" || len(tr) < 2 || traversalName(tr[1]) != name
		}) {
			m.add("TFCK_DEFAULT_INVALID", "warning", "The validation of this input fails with an error for the default. Every plan that omits the input fails.", at, cond.Expr.Range())
			return
		}
		if ds.HasErrors() || result.IsMarked() || !result.IsKnown() {
			continue
		}
		if answer, err := convert.Convert(result, cty.Bool); err != nil || !answer.IsNull() && answer.True() {
			continue
		}
		m.add("TFCK_DEFAULT_INVALID", "warning", "The default does not satisfy the validation of this input. Every plan that omits the input fails.", at, cond.Expr.Range())
		return
	}
}
