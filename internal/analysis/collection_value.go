package analysis

import (
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/marks"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

// HCL can lose a collection's element type before its final shape is known.
// Keep the value unknown; only use element types checked on a representative.
func (m *module) collectionValue(e hcl.Expression, ctx *hcl.EvalContext, v cty.Value, vars bindings, depth int, diagnose bool) cty.Value {
	if v.IsKnown() || !v.Type().HasDynamicTypes() || depth > 16 {
		return v
	}
	read := func(expr hcl.Expression, ctx *hcl.EvalContext, diagnose bool) (cty.Value, hcl.Diagnostics) {
		u, ds := m.value(expr, ctx, vars, depth+1, diagnose)
		if !ds.HasErrors() {
			u = m.collectionValue(expr, ctx, u, vars, depth+1, diagnose)
		}
		return u, ds
	}
	part := func(expr hcl.Expression, ctx *hcl.EvalContext) (cty.Value, hcl.Diagnostics) {
		return read(expr, ctx, false)
	}
	switch x := unparen(e).(type) {
	case *hclsyntax.ForExpr:
		coll, ds := part(x.CollExpr, ctx)
		outer, payload := marks.Split(coll)
		u, outerMarks := outer.Unmark()
		key, item := dynamicElement(u.Type())
		if payload != cty.NilVal {
			item = payload
		} else if u.IsKnown() && !u.IsNull() && u.CanIterateElements() && u.ContainsMarked() {
			if u.LengthInt() == 1 {
				it := u.ElementIterator()
				it.Next()
				key, item = it.Element()
			} else {
				item = marks.WithPossible(item, u)
			}
		}
		t := u.Type()
		if ds.HasErrors() || u.IsNull() || !(t.IsCollectionType() || t.IsObjectType() || t.IsTupleType()) {
			return marks.Uncertain(v)
		}
		inner := ctx.NewChild()
		inner.Variables = bindings{x.ValVar: item.WithMarks(outerMarks)}
		if x.KeyVar != "" && x.KeyVar != x.ValVar {
			inner.Variables[x.KeyVar] = key.WithMarks(outerMarks)
		}
		m.possible++
		defer func() { m.possible-- }()
		check := func(expr hclsyntax.Expression) (cty.Value, bool) {
			out, ds := part(expr, inner)
			if diagnose {
				m.evalDiags(expr, inner, out, ds, vars, x)
			}
			return out, !ds.HasErrors()
		}
		var filterMarks, keyMarks cty.ValueMarks
		if x.CondExpr != nil {
			cond, ok := check(x.CondExpr)
			cond, filterMarks = cond.Unmark()
			if !ok || cond.IsNull() {
				return marks.Uncertain(v).WithMarks(outerMarks, filterMarks)
			}
			if include, err := convert.Convert(cond, cty.Bool); err == nil && include.IsKnown() && include.False() {
				if x.KeyExpr != nil {
					return cty.EmptyObjectVal.WithMarks(outerMarks, filterMarks)
				}
				return cty.EmptyTupleVal.WithMarks(outerMarks, filterMarks)
			}
		}
		keyOK := true
		if x.KeyExpr != nil {
			key, ok := check(x.KeyExpr)
			keyMarks, keyOK = key.Marks(), ok
		}
		sample, ok := check(x.ValExpr)
		if !keyOK || !ok {
			return marks.WithPossible(marks.Uncertain(v).WithMarks(outerMarks, filterMarks, keyMarks), sample)
		}
		if x.Group {
			sample = marks.WithElement(cty.UnknownVal(cty.List(sample.Type())), sample)
		}
		vt := sample.Type()
		if x.KeyExpr != nil {
			vt = cty.Map(vt)
		} else {
			vt = cty.List(vt)
		}
		return marks.WithElement(cty.UnknownVal(vt).WithMarks(outerMarks, filterMarks, keyMarks), sample)
	case *hclsyntax.ConditionalExpr:
		a, da := part(x.TrueResult, ctx)
		b, db := part(x.FalseResult, ctx)
		if da.HasErrors() || db.HasErrors() || a.Type() == cty.DynamicPseudoType && !a.IsNull() || b.Type() == cty.DynamicPseudoType && !b.IsNull() {
			return v
		}
		copy := *x
		copy.TrueResult = &hclsyntax.LiteralValueExpr{Val: a, SrcRange: x.TrueResult.Range()}
		copy.FalseResult = &hclsyntax.LiteralValueExpr{Val: b, SrcRange: x.FalseResult.Range()}
		if u, ds := copy.Value(ctx); !ds.HasErrors() && !u.IsKnown() && (u.Type().IsCollectionType() || u.Type().IsTupleType() || u.Type().IsObjectType()) {
			return u.WithMarks(v.Marks())
		}
	case *hclsyntax.FunctionCallExpr:
		if x.ExpandFinal || len(x.Args) == 0 {
			return v
		}
		name := strings.TrimPrefix(x.Name, "core::")
		switch name {
		case "tolist", "tomap", "toset":
			if len(x.Args) != 1 {
				return v
			}
			u, ds := read(x.Args[0], ctx, diagnose && name == "toset")
			if ds.HasErrors() || u.Type().HasDynamicTypes() {
				return v
			}
			t := cty.List(cty.DynamicPseudoType)
			if name == "tomap" {
				t = cty.Map(cty.DynamicPseudoType)
			} else if name == "toset" {
				t = cty.Set(cty.DynamicPseudoType)
			}
			if out, err := convert.Convert(u, t); err == nil && !out.IsKnown() {
				return marks.SetConversion(out, u).WithMarks(v.Marks())
			}
		case "concat", "merge":
			et, out := cty.NilType, v
			for _, arg := range x.Args {
				u, ds := part(arg, ctx)
				t := u.Type()
				if ds.HasErrors() || name == "concat" && (u.IsNull() || !(t.IsListType() || t.IsTupleType())) || name == "merge" && !(t.IsMapType() || t.IsObjectType()) {
					return v
				}
				out = out.WithMarks(u.Marks())
				if u.IsNull() || t.IsTupleType() && t.Length() == 0 || t.IsObjectType() && len(t.AttributeTypes()) == 0 {
					continue
				}
				et = joinElementType(et, iteratedType(t))
			}
			if et != cty.NilType {
				if name == "merge" {
					return cty.UnknownVal(cty.Map(et)).WithMarks(out.Marks())
				}
				return cty.UnknownVal(cty.List(et)).WithMarks(out.Marks())
			}
		case "flatten":
			if len(x.Args) != 1 {
				return v
			}
			u, ds := part(x.Args[0], ctx)
			t := u.Type()
			if !ds.HasErrors() && !u.IsNull() && (t.IsListType() || t.IsSetType() || t.IsTupleType()) {
				if et := flattenedType(t, x.Args[0]); et != cty.NilType && et != cty.DynamicPseudoType {
					// Flatten promotes element marks to the result.
					_, marks := u.UnmarkDeep()
					return cty.UnknownVal(cty.List(et)).WithMarks(v.Marks(), marks)
				}
			}
		}
	case *hclsyntax.SplatExpr:
		u, ds := part(x.Source, ctx)
		t := u.Type()
		if ds.HasErrors() || u.IsKnown() || t == cty.DynamicPseudoType || t.IsListType() || t.IsTupleType() || t.IsSetType() {
			return v
		}
		raw, marks := u.Unmark()
		copy := *x
		copy.Source = &hclsyntax.LiteralValueExpr{Val: raw.RefineNotNull().WithMarks(marks), SrcRange: x.Source.Range()}
		if sample, ds := copy.Value(ctx); !ds.HasErrors() && sample.Type().IsTupleType() && sample.Type().Length() == 1 {
			return cty.UnknownVal(cty.List(sample.Type().TupleElementType(0))).RefineNotNull().WithMarks(v.Marks(), sample.Marks())
		}
	}
	return v
}

func joinElementType(a, b cty.Type) cty.Type {
	switch {
	case a == cty.NilType:
		return b
	case b == cty.NilType, a.Equals(b):
		return a
	default:
		return cty.DynamicPseudoType
	}
}

func flattenedType(t cty.Type, expr hcl.Expression) cty.Type {
	leaf := func(t cty.Type, e hcl.Expression) cty.Type {
		if t.IsListType() || t.IsSetType() || t.IsTupleType() {
			// Flatten retains a null sequence as a leaf. Only descend through
			// nested syntax that constructs a non-null sequence on success.
			switch unparen(e).(type) {
			case *hclsyntax.ForExpr, *hclsyntax.TupleConsExpr:
				return flattenedType(t, e)
			default:
				return cty.DynamicPseudoType
			}
		}
		return t
	}
	switch {
	case t.IsListType() || t.IsSetType():
		var child hcl.Expression
		if f, ok := unparen(expr).(*hclsyntax.ForExpr); ok && f.KeyExpr == nil {
			child = f.ValExpr
		}
		return leaf(t.ElementType(), child)
	case t.IsTupleType():
		tuple, _ := unparen(expr).(*hclsyntax.TupleConsExpr)
		et := cty.NilType
		for i, child := range t.TupleElementTypes() {
			var e hcl.Expression
			if tuple != nil && i < len(tuple.Exprs) {
				e = tuple.Exprs[i]
			}
			et = joinElementType(et, leaf(child, e))
		}
		return et
	default:
		return t
	}
}
