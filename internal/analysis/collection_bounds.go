package analysis

import (
	"math"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

// Bounds describe successful, non-null results. MaxInt stands for no upper bound.
type collectionBounds struct{ lower, upper int }

func valueBounds(v cty.Value) collectionBounds {
	v, _ = v.Unmark()
	if !v.IsNull() {
		t := v.Type()
		switch {
		case t.IsTupleType():
			return collectionBounds{t.Length(), t.Length()}
		case t.IsObjectType():
			n := len(t.AttributeTypes())
			return collectionBounds{n, n}
		case t.IsSetType() && v.IsKnown() && !v.Length().IsKnown():
			return collectionBounds{1, v.LengthInt()}
		case t.IsCollectionType():
			r := v.Range()
			return collectionBounds{r.LengthLowerBound(), r.LengthUpperBound()}
		}
	}
	return collectionBounds{0, math.MaxInt}
}

func sumLengths(a, b int) int { return int(addLengths(int64(a), int64(b), math.MaxInt)) }

func (b collectionBounds) either(other collectionBounds) collectionBounds {
	lower, upper := eitherBounds(b.lower, b.upper, other.lower, other.upper)
	return collectionBounds{lower, upper}
}

func (b collectionBounds) deduplicated() collectionBounds {
	return collectionBounds{distinctLower(b.lower), b.upper}
}

func (m *module) collectionBounds(e hcl.Expression, scope bindings, v cty.Value) collectionBounds {
	w := expansionWalkBudget
	return w.length(m, e, m.context(e, scope), v, scope)
}

func (w *expansionWalk) length(m *module, e hcl.Expression, ctx *hcl.EvalContext, v cty.Value, scope bindings) collectionBounds {
	best := valueBounds(v)
	if best.lower == best.upper || !w.step() || m.ctx.Err() != nil {
		return best
	}
	unknown := collectionBounds{0, math.MaxInt}
	read := func(e hcl.Expression) cty.Value {
		v, ds := e.Value(ctx)
		if ds.HasErrors() {
			return cty.DynamicVal
		}
		u, _ := v.Unmark()
		return u
	}
	sub := func(e hcl.Expression) collectionBounds { return w.length(m, e, ctx, read(e), scope) }
	var b collectionBounds
	switch x := unparen(e).(type) {
	case *hclsyntax.ScopeTraversalExpr:
		path := attrPath(x)
		if _, shadowed := scope["local"]; shadowed || !strings.HasPrefix(path, "local.") {
			return best
		}
		d := m.items[path]
		if d == nil || !d.done || d.invalid || d.expr == nil {
			return best
		}
		b = w.length(m, d.expr, m.context(d.expr, nil), d.val, nil)
	case *hclsyntax.ConditionalExpr:
		left, right := read(x.TrueResult), read(x.FalseResult)
		arm := func(e hcl.Expression, val cty.Value) collectionBounds {
			b := w.length(m, e, ctx, val, scope)
			if v.Type().IsSetType() && !v.Type().Equals(val.Type()) || v.Type() == cty.DynamicPseudoType {
				return b.deduplicated()
			}
			return b
		}
		cond, err := convert.Convert(read(x.Condition), cty.Bool)
		switch {
		case err == nil && cond.IsKnown() && !cond.IsNull() && cond.True():
			b = arm(x.TrueResult, left)
		case err == nil && cond.IsKnown() && !cond.IsNull(), left.IsNull():
			b = arm(x.FalseResult, right)
		case right.IsNull():
			b = arm(x.TrueResult, left)
		default:
			b = arm(x.TrueResult, left).either(arm(x.FalseResult, right))
		}
	case *hclsyntax.ForExpr:
		b = sub(x.CollExpr)
		if x.CondExpr != nil || x.Group {
			b.lower = 0
		}
	case *hclsyntax.ObjectConsExpr:
		b = collectionBounds{min(1, len(x.Items)), len(x.Items)}
	case *hclsyntax.SplatExpr:
		source := read(x.Source)
		t := source.Type()
		switch {
		case t.IsTupleType() || t.IsListType() || t.IsSetType():
			b = w.length(m, x.Source, ctx, source, scope)
		case t == cty.DynamicPseudoType:
			return best
		default:
			b = collectionBounds{0, 1}
			if source.Range().DefinitelyNotNull() {
				b.lower = 1
			}
		}
	case *hclsyntax.FunctionCallExpr:
		if x.ExpandFinal || len(x.Args) == 0 {
			return best
		}
		switch strings.TrimPrefix(x.Name, "core::") {
		case "concat":
			for _, a := range x.Args {
				part := sub(a)
				b = collectionBounds{sumLengths(b.lower, part.lower), sumLengths(b.upper, part.upper)}
			}
		case "tolist", "toset", "tomap", "values", "keys", "sensitive", "nonsensitive":
			if len(x.Args) != 1 {
				return best
			}
			b = sub(x.Args[0])
			if strings.HasSuffix(x.Name, "toset") && !(v.Type().IsSetType() && read(x.Args[0]).Type().Equals(v.Type())) {
				b = b.deduplicated()
			}
		case "lookup":
			if len(x.Args) < 2 || len(x.Args) > 3 {
				return best
			}
			obj := read(x.Args[0])
			key, err := provider.Text(read(x.Args[1]))
			if !obj.Type().IsObjectType() || obj.IsNull() || err != nil || !key.IsKnown() || key.IsNull() {
				return best
			}
			if obj.Type().HasAttribute(key.AsString()) {
				b = valueBounds(obj.GetAttr(key.AsString()))
				if cons, ok := unparen(x.Args[0]).(*hclsyntax.ObjectConsExpr); ok {
					for _, item := range slices.Backward(cons.Items) {
						k, err := provider.Text(read(item.KeyExpr))
						if err != nil || !k.IsKnown() || k.IsNull() {
							return best
						}
						if k.RawEquals(key) {
							b = sub(item.ValueExpr)
							break
						}
					}
				}
			} else if len(x.Args) == 3 {
				b = sub(x.Args[2])
			} else {
				return best
			}
		case "try", "coalesce":
			isTry := strings.HasSuffix(x.Name, "try")
			seen := false
			for _, a := range x.Args {
				arg := read(a)
				src, dst := arg.Type(), v.Type()
				if !arg.IsNull() {
					part := unknown
					if isTry || src.Equals(dst) || dst.IsMapType() && (src.IsObjectType() || src.IsMapType()) ||
						(dst.IsListType() || dst.IsSetType()) && (src.IsTupleType() || src.IsListType() || src.IsSetType()) {
						part = w.length(m, a, ctx, arg, scope)
						if !isTry && dst.IsSetType() && !src.Equals(dst) {
							part = part.deduplicated()
						}
					}
					if seen {
						b = b.either(part)
					} else {
						b, seen = part, true
					}
				}
				if isTry && len(scope) == 0 && m.fact(a, ctx).Safe || !isTry && src.Equals(dst) && arg.Range().DefinitelyNotNull() {
					break
				}
			}
			if !seen {
				return best
			}
		default:
			return best
		}
	default:
		return best
	}
	lower, upper := meetBounds(best.lower, best.upper, b.lower, b.upper)
	return collectionBounds{lower, upper}
}
