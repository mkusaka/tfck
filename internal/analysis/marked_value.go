package analysis

import (
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/marks"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

func (m *module) value(e hcl.Expression, ctx *hcl.EvalContext, vars bindings, depth int, diagnose bool) (cty.Value, hcl.Diagnostics) {
	if m.clean(e, vars) {
		return e.Value(ctx)
	}
	for scope := ctx; scope != nil; scope = scope.Parent() {
		for _, v := range scope.Variables {
			if marks.HasPayload(v) {
				if native, ok := e.(hclsyntax.Expression); ok {
					return m.markedValue(native, ctx, vars, depth, diagnose)
				}
				return opaqueValue(e, ctx)
			}
		}
	}
	return e.Value(ctx)
}

// Override evaluation, not the syntax tree used for diagnostics and references.
// HCL still implements the ordinary operations and their type checking.
type projectedExpr struct {
	hclsyntax.Expression
	eval func(hclsyntax.Expression, *hcl.EvalContext) (cty.Value, hcl.Diagnostics)
}

func (e projectedExpr) Value(ctx *hcl.EvalContext) (cty.Value, hcl.Diagnostics) {
	return e.eval(e.Expression, ctx)
}

func (m *module) markedValue(e hclsyntax.Expression, ctx *hcl.EvalContext, vars bindings, depth int, diagnose bool) (cty.Value, hcl.Diagnostics) {
	if depth > 24 {
		// shortcut: deep expressions retain redaction without payload paths.
		return opaqueValue(e, ctx)
	}
	next := func(e hclsyntax.Expression, ctx *hcl.EvalContext) (cty.Value, hcl.Diagnostics) {
		return m.markedValue(e, ctx, vars, depth+1, false)
	}
	wrap := func(e hclsyntax.Expression) hclsyntax.Expression {
		if e == nil {
			return nil
		}
		return projectedExpr{e, next}
	}
	wrapAll := func(exprs []hclsyntax.Expression) []hclsyntax.Expression {
		out := make([]hclsyntax.Expression, len(exprs))
		for i, e := range exprs {
			out[i] = wrap(e)
		}
		return out
	}
	switch x := unparen(e).(type) {
	case *hclsyntax.AnonSymbolExpr, *hclsyntax.LiteralValueExpr:
		return x.Value(ctx)
	case *hclsyntax.ScopeTraversalExpr:
		v, ds := x.Traversal[:1].TraverseAbs(ctx)
		return markedTraversal(v, ds, x.Traversal[1:])
	case *hclsyntax.RelativeTraversalExpr:
		v, ds := next(x.Source, ctx)
		if len(x.Traversal) != 0 && !ds.HasErrors() {
			key := cty.NilVal
			switch step := x.Traversal[0].(type) {
			case hcl.TraverseIndex:
				key = step.Key
			case hcl.TraverseAttr:
				key = cty.StringVal(step.Name)
			}
			if key != cty.NilVal {
				if selected := mergeOverride(x.Source, v, key, ctx, next); selected != cty.NilVal {
					return markedTraversal(selected, ds, x.Traversal[1:])
				}
			}
		}
		return markedTraversal(v, ds, x.Traversal)
	case *hclsyntax.IndexExpr:
		v, ds := next(x.Collection, ctx)
		key, kd := next(x.Key, ctx)
		ds = append(ds, kd...)
		if ds.HasErrors() {
			return cty.DynamicVal, ds
		}
		if selected := mergeOverride(x.Collection, v, key, ctx, next); selected != cty.NilVal {
			return selected, ds
		}
		out, id := markedIndex(v, key, x.BracketRange.Ptr())
		return out, append(ds, id...)
	case *hclsyntax.ForExpr:
		y := *x
		y.CollExpr, y.KeyExpr, y.ValExpr, y.CondExpr = wrap(x.CollExpr), wrap(x.KeyExpr), wrap(x.ValExpr), wrap(x.CondExpr)
		v, ds := y.Value(ctx)
		if !ds.HasErrors() {
			v = m.collectionValue(x, ctx, v, vars, depth+1, diagnose)
		}
		return v, ds
	case *hclsyntax.SplatExpr:
		source, ds := next(x.Source, ctx)
		if ds.HasErrors() {
			return cty.DynamicVal, ds
		}
		y := *x
		outer, item := marks.Split(source)
		y.Source, y.Each = markedLiteral(outer, x.Source), wrap(x.Each)
		v, vd := y.Value(ctx)
		if item != cty.NilVal && (source.Type().IsListType() || source.Type().IsSetType()) && !vd.HasErrors() {
			y.Source = markedLiteral(cty.TupleVal([]cty.Value{item}), x.Source)
			if tuple, td := y.Value(ctx); !td.HasErrors() && tuple.Type().IsTupleType() && tuple.IsKnown() && tuple.LengthInt() == 1 {
				v = marks.WithElement(v, tuple.Index(cty.Zero))
			} else {
				v = marks.WithPossible(v, item)
			}
		}
		return v, append(ds, vd...)
	case *hclsyntax.TupleConsExpr:
		y := *x
		y.Exprs = wrapAll(x.Exprs)
		return y.Value(ctx)
	case *hclsyntax.ObjectConsExpr:
		y := *x
		y.Items = make([]hclsyntax.ObjectConsItem, len(x.Items))
		for i, item := range x.Items {
			y.Items[i] = hclsyntax.ObjectConsItem{KeyExpr: wrap(item.KeyExpr), ValueExpr: wrap(item.ValueExpr)}
		}
		return y.Value(ctx)
	case *hclsyntax.ObjectConsKeyExpr:
		if x.ForceNonLiteral || hcl.ExprAsKeyword(x.Wrapped) == "" {
			if tr, ok := x.Wrapped.(*hclsyntax.ScopeTraversalExpr); x.ForceNonLiteral || !ok || len(tr.Traversal) < 2 {
				return next(x.Wrapped, ctx)
			}
		}
	case *hclsyntax.TemplateWrapExpr:
		return next(x.Wrapped, ctx)
	case *hclsyntax.TemplateExpr:
		y := *x
		y.Parts = wrapAll(x.Parts)
		v, ds := y.Value(ctx)
		return marks.Uncertain(v), ds
	case *hclsyntax.TemplateJoinExpr:
		y := *x
		y.Tuple = wrap(x.Tuple)
		v, ds := y.Value(ctx)
		return marks.Uncertain(v), ds
	case *hclsyntax.BinaryOpExpr:
		y := *x
		y.LHS, y.RHS = wrap(x.LHS), wrap(x.RHS)
		v, ds := y.Value(ctx)
		return marks.Uncertain(v), ds
	case *hclsyntax.UnaryOpExpr:
		y := *x
		y.Val = wrap(x.Val)
		v, ds := y.Value(ctx)
		return marks.Uncertain(v), ds
	case *hclsyntax.ConditionalExpr:
		y := *x
		y.Condition, y.TrueResult, y.FalseResult = wrap(x.Condition), wrap(x.TrueResult), wrap(x.FalseResult)
		cond, cd := next(x.Condition, ctx)
		raw, _ := cond.Unmark()
		if b, err := convert.Convert(raw, cty.Bool); !cd.HasErrors() && err == nil && b.IsKnown() && !b.IsNull() {
			// HCL checks both branches' types and unions their outer marks.
			// Only the selected branch contributes element marks.
			outer := func(e hclsyntax.Expression, ctx *hcl.EvalContext) (cty.Value, hcl.Diagnostics) {
				v, ds := next(e, ctx)
				v, _ = marks.Split(v)
				return v, ds
			}
			if b.True() {
				y.FalseResult = projectedExpr{x.FalseResult, outer}
			} else {
				y.TrueResult = projectedExpr{x.TrueResult, outer}
			}
			y.Condition = markedLiteral(cond, x.Condition)
			return y.Value(ctx)
		}
		v, ds := y.Value(ctx)
		return marks.Uncertain(v), ds
	case *hclsyntax.FunctionCallExpr:
		return m.markedCall(x, ctx, next)
	}
	return opaqueValue(e, ctx)
}

func opaqueValue(e hcl.Expression, ctx *hcl.EvalContext) (cty.Value, hcl.Diagnostics) {
	v, ds := e.Value(ctx)
	for _, tr := range e.Variables() {
		if source, td := tr.TraverseAbs(ctx); !td.HasErrors() && marks.HasPayload(source) {
			v = marks.WithPossible(v, source)
		}
	}
	return marks.Uncertain(v), ds
}

func markedLiteral(v cty.Value, e hcl.Expression) *hclsyntax.LiteralValueExpr {
	return &hclsyntax.LiteralValueExpr{Val: v, SrcRange: e.Range()}
}

func markedTraversal(v cty.Value, ds hcl.Diagnostics, path hcl.Traversal) (cty.Value, hcl.Diagnostics) {
	for _, step := range path {
		if ds.HasErrors() {
			break
		}
		var more hcl.Diagnostics
		switch s := step.(type) {
		case hcl.TraverseIndex:
			v, more = markedIndex(v, s.Key, s.SrcRange.Ptr())
		case hcl.TraverseAttr:
			if v.Type().IsMapType() && !v.IsKnown() {
				v, more = markedIndex(v, cty.StringVal(s.Name), s.SrcRange.Ptr())
			} else {
				v, more = s.TraversalStep(v)
			}
		}
		ds = append(ds, more...)
	}
	return v, ds
}

func markedIndex(v, key cty.Value, r *hcl.Range) (cty.Value, hcl.Diagnostics) {
	outer, item := marks.Split(v)
	out, ds := hcl.Index(outer, key, r)
	if item != cty.NilVal && !ds.HasErrors() && !out.IsKnown() {
		if out.Type().Equals(item.Type()) {
			out = item.WithSameMarks(out)
		} else {
			out = marks.WithPossible(out, item)
		}
	}
	if !ds.HasErrors() && (!out.IsKnown() || key.IsMarked()) {
		out = marks.WithPossible(out, key)
		if !key.IsKnown() && outer.IsKnown() {
			out = marks.WithPossible(out, outer)
		}
	}
	return out, ds
}

func (m *module) markedCall(x *hclsyntax.FunctionCallExpr, ctx *hcl.EvalContext, next func(hclsyntax.Expression, *hcl.EvalContext) (cty.Value, hcl.Diagnostics)) (cty.Value, hcl.Diagnostics) {
	name := strings.TrimPrefix(x.Name, "core::")
	y := *x
	y.Args = make([]hclsyntax.Expression, len(x.Args))
	payload, uncertain, conversion := cty.NilVal, cty.DynamicVal, cty.NilVal
	uniformMerge, tried := true, 0
	for i, arg := range x.Args {
		y.Args[i] = projectedExpr{arg, func(e hclsyntax.Expression, ctx *hcl.EvalContext) (cty.Value, hcl.Diagnostics) {
			v, ds := next(e, ctx)
			if name == "try" {
				tried = i + 1
			}
			if ds.HasErrors() {
				return v, ds
			}
			if !x.ExpandFinal && (name == "merge" || len(x.Args) == 1 && (name == "values" || name == "keys" || name == "length")) {
				outer, item := marks.Split(v)
				if name == "merge" {
					raw, _ := v.Unmark()
					if item != cty.NilVal {
						uniformMerge = uniformMerge && (payload == cty.NilVal || payload.RawEquals(item))
						uncertain = marks.WithPossible(uncertain, item)
					} else if !raw.IsNull() && (!raw.IsKnown() || !raw.CanIterateElements() || raw.LengthInt() != 0) {
						uniformMerge = false
						uncertain = marks.WithPossible(uncertain, raw)
					}
				}
				if item != cty.NilVal {
					payload = item
				}
				return outer, ds
			}
			switch name {
			case "toset":
				conversion = v
				return v, ds
			case "sensitive", "nonsensitive", "ephemeralasnull", "issensitive", "tolist", "tomap":
				return v, ds
			}
			if marks.HasPayload(v) || name == "try" {
				uncertain = marks.WithPossible(uncertain, v)
			}
			return marks.Uncertain(v), ds
		}}
	}
	v, ds := y.Value(ctx)
	if ds.HasErrors() || name == "can" {
		return v, ds
	}
	if !x.ExpandFinal && conversion != cty.NilVal {
		return marks.SetConversion(v, conversion), ds
	}
	if payload != cty.NilVal && (name == "values" || name == "merge" && uniformMerge) {
		if name == "merge" && v.Type() == cty.DynamicPseudoType {
			v = cty.UnknownVal(cty.Map(payload.Type())).WithSameMarks(v)
		}
		if v.Type().IsCollectionType() && v.Type().ElementType().Equals(payload.Type()) {
			return marks.WithElement(v, payload), ds
		}
	}
	if name == "merge" && !x.ExpandFinal && v.IsKnown() {
		return v, ds
	}
	if name == "merge" && !x.ExpandFinal && uncertain.IsMarked() && (v.Type().IsMapType() || v.Type() == cty.DynamicPseudoType) {
		// Merge does not make map keys depend on marks from map values.
		if v.Type() == cty.DynamicPseudoType {
			v = cty.UnknownVal(cty.Map(cty.DynamicPseudoType)).WithSameMarks(v)
		}
		return marks.WithElement(v, cty.UnknownVal(v.Type().ElementType()).WithSameMarks(uncertain)), ds
	}
	if name == "try" && !x.ExpandFinal && !v.IsWhollyKnown() {
		// HCL stops at the first unknown argument, even if that argument
		// could still fail. Account for the remaining fallback marks.
		for _, arg := range x.Args[tried:] {
			fallback, fd := next(arg, ctx)
			if !fd.HasErrors() {
				uncertain = marks.WithPossible(uncertain, fallback)
				if fallback.IsWhollyKnown() {
					break
				}
			}
		}
	}
	return v.WithSameMarks(uncertain), ds
}

// A later known merge entry shadows an earlier virtual payload at that key.
func mergeOverride(expr hclsyntax.Expression, result, key cty.Value, ctx *hcl.EvalContext, read func(hclsyntax.Expression, *hcl.EvalContext) (cty.Value, hcl.Diagnostics)) cty.Value {
	x, ok := unparen(expr).(*hclsyntax.FunctionCallExpr)
	if !ok || x.ExpandFinal || strings.TrimPrefix(x.Name, "core::") != "merge" || !marks.HasPayload(result) {
		return cty.NilVal
	}
	rawKey, _ := key.Unmark()
	if rawKey.Type() != cty.String || !rawKey.IsKnown() || rawKey.IsNull() {
		return cty.NilVal
	}
	selected := cty.NilVal
	var outerMarks []cty.ValueMarks
	for _, v := range slices.Backward(x.Args) {
		v, ds := read(v, ctx)
		if ds.HasErrors() {
			return cty.NilVal
		}
		v, _ = marks.Split(v)
		v, vm := v.Unmark()
		outerMarks = append(outerMarks, vm)
		if selected != cty.NilVal || v.IsNull() {
			continue
		}
		switch t := v.Type(); {
		case t.IsObjectType():
			if t.HasAttribute(rawKey.AsString()) {
				selected = v.GetAttr(rawKey.AsString())
			}
		case t.IsMapType() && v.IsKnown():
			if found := v.HasIndex(rawKey); found.IsKnown() && found.True() {
				selected = v.Index(rawKey)
			}
		default:
			return cty.NilVal
		}
	}
	if selected != cty.NilVal {
		return marks.WithPossible(selected.WithMarks(outerMarks...), key)
	}
	return cty.NilVal
}
