package analysis

import (
	"maps"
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
		if d.Severity != hcl.DiagError {
			continue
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
		m.hclDiagnostic(d, msg, details)
	}
}

func (m *module) fixedAttributeShape(expr hcl.Expression, d *hcl.Diagnostic, vars bindings, representative *hclsyntax.ForExpr) bool {
	scope := m.bindingTypes(vars)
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
				if item.block.Type == "data" {
					i = 3
				}
				if (item.block.Type == "resource" || item.block.Type == "data") && len(e.Traversal) > i {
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
	for i := len(scopes) - 1; i >= 0; i-- {
		if inner == nil || inner == ctx {
			return false
		}
		inner = inner.Parent()
		v := diagnosticValue(scopes[i].CollExpr, inner)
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
	case "Invalid index":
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
					if _, err := convert.Convert(key, want); err != nil || key.IsNull() {
						return provider.Details{Expected: provider.TypeName(want), Actual: diagnosticType(key)}
					}
				}
			}
		}
		return provider.Details{}
	default:
		return provider.Details{}
	}
	return provider.Details{Expected: expected, Actual: diagnosticType(diagnosticValue(actual, d.EvalContext))}
}

func functionArgumentType(expr hcl.Expression, d *hcl.Diagnostic) (string, hcl.Expression) {
	extra, ok := d.Extra.(hclsyntax.FunctionCallDiagExtra)
	if !ok {
		return "", nil
	}
	name := extra.CalledFunctionName()
	argErr, hasIndex := extra.FunctionCallError().(function.ArgError)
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
