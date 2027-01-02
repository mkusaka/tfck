package analysis

import (
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
	"github.com/zclconf/go-cty/cty/function"
)

func (m *module) evalDiags(expr hcl.Expression, ctx *hcl.EvalContext, result cty.Value, ds hcl.Diagnostics, vars bindings, representative *hclsyntax.ForExpr) {
	for _, d := range ds {
		if d.Severity != hcl.DiagError || m.providerFunctionDiagnostic(d) {
			continue
		}
		if m.lookupInProjection(d) {
			continue
		}
		if d.Summary == "Inconsistent conditional result types" {
			if cond, ok := d.Expression.(*hclsyntax.ConditionalExpr); ok {
				if retry, relaxed := m.conditionalInstanceDiags(cond, d.EvalContext); relaxed {
					m.evalDiags(expr, ctx, result, retry, vars, representative)
					continue
				}
			}
		}
		var msg string
		var details provider.Details
		if d.Subject != nil && d.Expression != nil {
			visible := !result.IsMarked() && diagnosticScopeVisible(expr, ctx, d)
			if d.Summary == "Unsupported attribute" {
				msg, details = unsupportedAttribute(d, visible)
				if m.FixSources && details.Suggestion != "" && !m.fixedAttributeShape(expr, d, vars, representative) {
					// Keep the display suggestion, but not a repair based on one instance.
					details.AmbiguousSuggestion = true
				}
			} else if visible {
				details = typeDetails(expr, d)
			}
		}
		if m.possible > 0 && (details.Expected == noElement || details.Expected == noKey) {
			continue // Perhaps this instance exists only together with the element.
		}
		m.hclDiagnostic(d, msg, details)
	}
}

const (
	noElement = "an element, but there is none"
	noKey     = "a key, but there is none"
)

// A for expression over an unknown collection is represented by a map, but its
// real result is an object, where a default can have any type.
func (m *module) lookupInProjection(d *hcl.Diagnostic) bool {
	x, ok := d.Expression.(*hclsyntax.FunctionCallExpr)
	return ok && strings.TrimPrefix(x.Name, "core::") == "lookup" && !x.ExpandFinal && len(x.Args) == 3 && d.Summary == "Error in function call" &&
		diagnosticValue(x.Args[0], d.EvalContext).Type().IsMapType() && m.fromObjectFor(x.Args[0], 0)
}

func (m *module) fromObjectFor(e hcl.Expression, depth int) bool {
	if depth > 24 {
		return false
	}
	switch x := unparen(e).(type) {
	case *hclsyntax.ForExpr:
		return x.KeyExpr != nil
	case *hclsyntax.ScopeTraversalExpr:
		d := m.items[referenceKey(x.Traversal)]
		return d != nil && x.Traversal.RootName() == "local" && m.fromObjectFor(d.expr, depth+1)
	case *hclsyntax.ConditionalExpr:
		return m.fromObjectFor(x.TrueResult, depth+1) || m.fromObjectFor(x.FalseResult, depth+1)
	case *hclsyntax.FunctionCallExpr:
		if name := strings.TrimPrefix(x.Name, "core::"); name == "merge" || name == "try" {
			return slices.ContainsFunc(x.Args, func(a hclsyntax.Expression) bool { return m.fromObjectFor(a, depth+1) })
		}
	}
	return false
}

func (m *module) fixedAttributeShape(expr hcl.Expression, d *hcl.Diagnostic, vars bindings, representative *hclsyntax.ForExpr) bool {
	scope := m.bindingTypes(expr, vars)
	bind := func(f *hclsyntax.ForExpr) {
		scope = forTypes(f, m.exactType(f.CollExpr, scope, 0), scope)
	}
	if representative != nil {
		bind(representative)
	}
	if native, ok := expr.(hclsyntax.Expression); ok {
		_ = hclsyntax.VisitAll(native, func(n hclsyntax.Node) hcl.Diagnostics {
			if f, ok := n.(*hclsyntax.ForExpr); ok && f.Range().ContainsPos(d.Subject.Start) && !f.CollExpr.Range().ContainsPos(d.Subject.Start) {
				bind(f)
			}
			return nil
		})
	}
	var steps hcl.Traversal
	var t cty.Type
	switch e := d.Expression.(type) {
	case *hclsyntax.ScopeTraversalExpr:
		t, steps = m.exactRoot(e.Traversal, scope)
		if t == cty.DynamicPseudoType && scope[e.Traversal.RootName()] == cty.NilType {
			if item := m.items[referenceKey(e.Traversal)]; item != nil && item.block != nil {
				// A resource's direct attributes are shared across its instances.
				// Do not extrapolate to arbitrary object values within them.
				i := 2
				if item.block.Type != "resource" {
					i = 3
				}
				if (item.block.Type == "resource" || item.block.Type == "data" || item.block.Type == "ephemeral") && len(e.Traversal) > i {
					return e.Traversal[i].SourceRange() == *d.Subject
				}
			}
		}
	case *hclsyntax.RelativeTraversalExpr:
		t, steps = m.exactType(e.Source, scope, 0), e.Traversal
	}
	for _, step := range steps {
		if a, ok := step.(hcl.TraverseAttr); ok && a.SrcRange == *d.Subject {
			return t.IsObjectType() && !t.HasAttribute(a.Name)
		}
		t = traversedType(t, hcl.Traversal{step})
	}
	return false
}

// The representative type is useful for checking an instance, but cannot
// establish a conditional type mismatch that depends on the instance existing.
func (m *module) conditionalInstanceDiags(cond *hclsyntax.ConditionalExpr, ctx *hcl.EvalContext) (hcl.Diagnostics, bool) {
	if ctx == nil {
		return nil, false
	}
	walk := expansionWalkBudget
	inner := m.withoutOptionalInstances(ctx, &walk, map[*decl]cty.Value{}, cond.TrueResult, cond.FalseResult)
	if inner == ctx {
		return nil, false
	}
	_, ds := cond.Value(inner)
	for _, d := range ds {
		if d.Summary == "Inconsistent conditional result types" && d.Context != nil && *d.Context == cond.Range() {
			return nil, false
		}
	}
	return ds, true
}

func (m *module) withoutOptionalInstances(ctx *hcl.EvalContext, walk *expansionWalk, locals map[*decl]cty.Value, exprs ...hcl.Expression) *hcl.EvalContext {
	inner := ctx.NewChild()
	inner.Variables = bindings{}
	for _, expr := range exprs {
		var projected map[hcl.Range]hcl.Traversal
		for _, tr := range expr.Variables() {
			if !walk.step() {
				return ctx
			}
			d := m.items[referenceKey(tr)]
			root, base := tr.RootName(), 2
			if d == nil || !d.virtual && (root != "local" || !d.done || d.invalid || d.expr == nil) {
				continue
			}
			if root == "data" || root == "ephemeral" {
				base = 3
			}
			path := tr[base:]
			if root != "local" {
				if len(path) == 0 {
					if projected == nil {
						projected = indexedTraversals(expr)
					}
					path = projected[tr.SourceRange()]
				}
				if len(path) == 0 {
					continue
				}
			}
			v := inner.Variables[root]
			for c := ctx; v == cty.NilVal && c != nil; c = c.Parent() {
				v = c.Variables[root]
			}
			var replace func(cty.Value, hcl.Traversal) cty.Value
			replace = func(v cty.Value, steps hcl.Traversal) cty.Value {
				if len(steps) > 0 {
					name := traversalName(steps[0])
					if v == cty.NilVal || !v.IsKnown() || v.IsNull() || !v.Type().IsObjectType() || !v.Type().HasAttribute(name) {
						return v
					}
					u, marks := v.Unmark()
					attrs := u.AsValueMap()
					attrs[name] = replace(attrs[name], steps[1:])
					return cty.ObjectVal(attrs).WithMarks(marks)
				}
				if root == "local" {
					if !v.RawEquals(d.val) {
						return v
					}
					alt, seen := locals[d]
					if !seen {
						locals[d] = cty.NilVal
						// The local is already resolved; this replay is only a type check.
						prev := m.current
						m.current = nil
						local := m.context(d.expr, nil)
						m.current = prev
						if adjusted := m.withoutOptionalInstances(local, walk, locals, d.expr); adjusted != local {
							alt = diagnosticValue(d.expr, adjusted)
							locals[d] = alt
						}
					}
					if alt != cty.NilVal {
						return alt
					}
					return v
				}
				t := v.Type()
				if t.IsListType() {
					ix, ok := path[0].(hcl.TraverseIndex)
					if !ok {
						return v
					}
					if nonnegativeInteger(ix.Key) {
						u, _ := v.Unmark()
						if i, acc := ix.Key.AsBigFloat().Int64(); acc == 0 && i < int64(u.Range().LengthLowerBound()) {
							return v
						}
					}
				} else if !t.IsMapType() {
					return v
				}
				_, marks := v.UnmarkDeep()
				return cty.DynamicVal.WithMarks(marks)
			}
			if relaxed := replace(v, tr[1:base]); !v.RawEquals(relaxed) {
				inner.Variables[root] = relaxed
			}
		}
	}
	if len(inner.Variables) == 0 {
		return ctx
	}
	return inner
}

// HCL drops a collection's outer marks when binding comprehension variables.
// Recover the enclosing collections before inspecting values in those scopes.
func diagnosticScopeVisible(expr hcl.Expression, ctx *hcl.EvalContext, d *hcl.Diagnostic) bool {
	inner := d.EvalContext
	if inner == ctx {
		return true
	}
	native, ok := expr.(hclsyntax.Expression)
	if !ok {
		return false
	}
	var scopes []*hclsyntax.ForExpr
	hclsyntax.VisitAll(native, func(n hclsyntax.Node) hcl.Diagnostics {
		if f, ok := n.(*hclsyntax.ForExpr); ok && f.Range().ContainsPos(d.Subject.Start) && !f.CollExpr.Range().ContainsPos(d.Subject.Start) {
			scopes = append(scopes, f)
		}
		return nil
	})
	for _, scope := range slices.Backward(scopes) {
		if inner == nil || inner == ctx {
			return false
		}
		inner = inner.Parent()
		v := diagnosticValue(scope.CollExpr, inner)
		if v == cty.NilVal || v.ContainsMarked() {
			return false
		}
	}
	return inner == ctx
}

func diagnosticValue(expr hcl.Expression, ctx *hcl.EvalContext) (v cty.Value) {
	// A second evaluation is only for display; never replace the original error.
	defer func() {
		if recover() != nil {
			v = cty.NilVal
		}
	}()
	v, ds := expr.Value(ctx)
	if ds.HasErrors() {
		return cty.NilVal
	}
	return v
}

func unsupportedAttribute(d *hcl.Diagnostic, visible bool) (string, provider.Details) {
	var traversal hcl.Traversal
	var source hclsyntax.Expression
	switch expr := d.Expression.(type) {
	case *hclsyntax.ScopeTraversalExpr:
		traversal = expr.Traversal
	case *hclsyntax.RelativeTraversalExpr:
		traversal, source = expr.Traversal, expr.Source
	}
	for i, step := range traversal {
		a, ok := step.(hcl.TraverseAttr)
		if !ok || a.SrcRange != *d.Subject || !identifier(a.Name) {
			continue
		}
		msg := "Unsupported attribute " + a.Name
		if !visible {
			return msg, provider.Details{}
		}
		var v cty.Value
		if source == nil {
			prefix := &hclsyntax.ScopeTraversalExpr{Traversal: traversal[:i]}
			v = diagnosticValue(prefix, d.EvalContext)
		} else {
			prefix := &hclsyntax.RelativeTraversalExpr{Source: source, Traversal: traversal[:i]}
			v = diagnosticValue(prefix, d.EvalContext)
		}
		if v != cty.NilVal && v.Type().IsObjectType() && !v.ContainsMarked() {
			return msg, provider.Names(a.Name, maps.Keys(v.Type().AttributeTypes()))
		}
		return msg, provider.Details{Actual: diagnosticType(v)}
	}
	return "", provider.Details{}
}

func diagnosticType(v cty.Value) string {
	if v == cty.NilVal || v.ContainsMarked() {
		return ""
	}
	if v.IsNull() {
		return "null"
	}
	return provider.TypeName(v.Type())
}

func diagnosticContextNode(expr hcl.Expression, r *hcl.Range) hclsyntax.Node {
	var node hclsyntax.Node
	if native, ok := expr.(hclsyntax.Expression); ok && r != nil {
		hclsyntax.VisitAll(native, func(n hclsyntax.Node) hcl.Diagnostics {
			if node == nil && n.Range() == *r {
				node = n
			}
			return nil
		})
	}
	return node
}

func typeDetails(expr hcl.Expression, d *hcl.Diagnostic) provider.Details {
	actual := d.Expression
	var expected string
	switch d.Summary {
	case "Invalid function argument", "Error in function call":
		var arg hcl.Expression
		expected, arg = functionArgumentType(expr, d)
		if arg != nil {
			actual = arg
		}
		if expected == "" && d.Summary == "Error in function call" {
			return provider.Details{}
		}
	case "Invalid operand":
		switch op := diagnosticContextNode(expr, d.Context).(type) {
		case *hclsyntax.UnaryOpExpr:
			expected = provider.TypeName(op.Op.Impl.Params()[0].Type)
		case *hclsyntax.BinaryOpExpr:
			i := 0
			if op.RHS == actual {
				i = 1
			}
			expected = provider.TypeName(op.Op.Impl.Params()[i].Type)
		}
	case "Inconsistent conditional result types":
		if conditional, ok := d.Expression.(*hclsyntax.ConditionalExpr); ok {
			expected = diagnosticType(diagnosticValue(conditional.TrueResult, d.EvalContext))
			actual = conditional.FalseResult
		}
	case "Incorrect condition type", "Null condition", "Invalid 'for' condition":
		expected = "bool"
	case "Iteration over non-iterable value", "Iteration over null value":
		expected = "list, set, tuple, map or object"
	case "Invalid index", "Missing map element":
		if details := traversalDetails(actual, d.EvalContext); details.Expected != "" {
			return details
		}
		if index, ok := actual.(*hclsyntax.IndexExpr); ok {
			v := diagnosticValue(index.Collection, d.EvalContext)
			if v != cty.NilVal && !v.ContainsMarked() {
				key := diagnosticValue(index.Key, d.EvalContext)
				t := v.Type()
				want := cty.String
				if t.IsListType() || t.IsTupleType() {
					want = cty.Number
				} else if !t.IsMapType() && !t.IsObjectType() {
					return provider.Details{Expected: "list, tuple, map or object", Actual: diagnosticType(v)}
				}
				if key != cty.NilVal {
					converted, err := convert.Convert(key, want)
					if err != nil || key.IsNull() {
						return provider.Details{Expected: provider.TypeName(want), Actual: diagnosticType(key)}
					}
					if v.IsKnown() && !v.IsNull() && converted.IsKnown() && !converted.ContainsMarked() {
						return availableKeys(v, converted)
					}
				}
			}
		}
		return provider.Details{}
	default:
		return provider.Details{}
	}
	value := diagnosticValue(actual, d.EvalContext)
	if found := diagnosticType(value); found != expected {
		return provider.Details{Expected: expected, Actual: found}
	}
	return provider.Details{Actual: provider.Display(value)} // The type is right, but not the value.
}

// traversalDetails finds the step with a missing key, as in var.rules[0]["port"].
func traversalDetails(e hcl.Expression, ctx *hcl.EvalContext) provider.Details {
	var v cty.Value
	var steps hcl.Traversal
	switch x := e.(type) {
	case *hclsyntax.ScopeTraversalExpr:
		root, ds := x.Traversal[:1].TraverseAbs(ctx)
		if ds.HasErrors() {
			return provider.Details{}
		}
		v, steps = root, x.Traversal[1:]
	case *hclsyntax.RelativeTraversalExpr:
		v, steps = diagnosticValue(x.Source, ctx), x.Traversal
	}
	for _, step := range steps {
		if v == cty.NilVal || v.ContainsMarked() || !v.IsKnown() || v.IsNull() {
			break
		}
		next, ds := step.TraversalStep(v)
		if !ds.HasErrors() {
			v = next
			continue
		}
		key, want := cty.NilVal, cty.String
		switch s := step.(type) {
		case hcl.TraverseIndex:
			key = s.Key
		case hcl.TraverseAttr:
			key = cty.StringVal(s.Name)
		}
		if t := v.Type(); t.IsListType() || t.IsTupleType() {
			want = cty.Number
		} else if !t.IsMapType() && !t.IsObjectType() {
			break
		}
		if converted, err := convert.Convert(key, want); key != cty.NilVal && err == nil && converted.IsKnown() && !converted.IsNull() {
			return availableKeys(v, converted)
		}
		break
	}
	return provider.Details{}
}

// availableKeys says what a collection has instead of a missing key.
func availableKeys(v, key cty.Value) provider.Details {
	n := v.LengthInt()
	if key.Type() == cty.String {
		names := provider.Names(key.AsString(), func(yield func(string) bool) {
			for it := v.ElementIterator(); it.Next(); {
				if k, _ := it.Element(); !k.IsKnown() || k.IsMarked() || !yield(k.AsString()) {
					return
				}
			}
		})
		if n == 0 {
			names.Expected = noKey
		}
		return provider.Details{Expected: names.Expected, Actual: provider.Display(key)}
	}
	expected := "index from 0 to " + strconv.Itoa(n-1)
	switch n {
	case 0:
		expected = noElement
	case 1:
		expected = "index 0"
	}
	return provider.Details{Expected: expected, Actual: provider.Display(key)}
}

func functionArgumentType(expr hcl.Expression, d *hcl.Diagnostic) (string, hcl.Expression) {
	extra, ok := d.Extra.(hclsyntax.FunctionCallDiagExtra)
	if !ok {
		return "", nil
	}
	name := extra.CalledFunctionName()
	var argErr function.ArgError
	hasIndex := errors.As(extra.FunctionCallError(), &argErr)
	if d.Summary == "Invalid function argument" {
		i := -1
		if hasIndex {
			i = argErr.Index
		} else if call, ok := diagnosticContextNode(expr, d.Context).(*hclsyntax.FunctionCallExpr); ok && !call.ExpandFinal {
			for index, arg := range call.Args {
				if arg == d.Expression {
					i = index
					break
				}
			}
		}
		for ctx := d.EvalContext; ctx != nil; ctx = ctx.Parent() {
			fn, ok := ctx.Functions[name]
			if !ok {
				continue
			}
			params, variadic := fn.Params(), fn.VarParam()
			if variadic != nil {
				if i >= len(params) {
					i = len(params)
				}
				params = append(params, *variadic)
			}
			var expected cty.Type
			for index, p := range params {
				if index == i || i < 0 && strings.HasPrefix(d.Detail, "Invalid value for "+strconv.Quote(p.Name)+" parameter:") {
					if expected != cty.NilType && !expected.Equals(p.Type) {
						return "", nil
					}
					expected = p.Type
				}
			}
			if expected != cty.NilType && expected != cty.DynamicPseudoType {
				return provider.TypeName(expected), nil
			}
			break
		}
	}
	// Some builtins use a dynamic parameter and check its type themselves.
	name = strings.TrimPrefix(name, "core::")
	var want string
	switch name {
	case "length":
		want = "string, list, tuple, set, map or object"
	case "tonumber", "tostring", "tobool":
		want = "value convertible to " + strings.TrimPrefix(name, "to")
	case "tolist", "toset", "tomap":
		want = "value convertible to " + strings.TrimPrefix(name, "to") + "(any)"
	}
	if call, ok := d.Expression.(*hclsyntax.FunctionCallExpr); ok && want != "" && len(call.Args) == 1 && !call.ExpandFinal {
		return want, call.Args[0]
	}
	if hasIndex {
		return want, nil
	}
	return "", nil
}
