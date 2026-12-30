package analysis

import (
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// Safety describes evaluation, independently of whether the result can be null.
// No inference probe evaluates a function, reads files or executes a provider.
type facts struct {
	Safe, NonNull, Null, NonEmpty bool
	Type                          cty.Type
	defaults                      *typeexpr.Defaults
}

func valueFacts(v cty.Value) facts {
	if v == cty.NilVal {
		return facts{Type: cty.DynamicPseudoType}
	}
	u, _ := v.Unmark()
	f := facts{Type: u.Type(), Safe: true, Null: u.IsNull()}
	if !u.IsKnown() {
		f.NonNull = u.Range().DefinitelyNotNull()
		return f
	}
	f.NonNull = !f.Null
	if f.NonNull && f.Type == cty.String {
		f.NonEmpty = u.AsString() != ""
	}
	return f
}
func (m *module) fact(e hcl.Expression, ctx *hcl.EvalContext) facts {
	return m.factsAt(e, ctx, 0)
}
func (m *module) factsAt(e hcl.Expression, ctx *hcl.EvalContext, depth int) facts {
	unknown := facts{Type: cty.DynamicPseudoType}
	if depth > 24 || e == nil {
		return unknown
	}
	sub := func(x hcl.Expression) facts { return m.factsAt(x, ctx, depth+1) }
	switch x := e.(type) {
	case *hclsyntax.LiteralValueExpr:
		return valueFacts(x.Val)
	case *hclsyntax.ParenthesesExpr:
		return sub(x.Expression)
	case *hclsyntax.TemplateExpr:
		if x.IsStringLiteral() {
			v, ds := x.Value(nil)
			if !ds.HasErrors() {
				return valueFacts(v)
			}
		}
	case *hclsyntax.TemplateWrapExpr:
		return sub(x.Wrapped)
	case *hclsyntax.ConditionalExpr:
		a, b, c := sub(x.TrueResult), sub(x.FalseResult), sub(x.Condition)
		t := a.Type
		if !a.Type.Equals(b.Type) {
			t = cty.DynamicPseudoType
		}
		return facts{Safe: c.Safe && c.NonNull && c.Type == cty.Bool && a.Safe && b.Safe && t != cty.DynamicPseudoType, Type: t, NonNull: a.NonNull && b.NonNull, Null: a.Null && b.Null, NonEmpty: a.NonEmpty && b.NonEmpty}
	case *hclsyntax.ObjectConsExpr:
		attrs := map[string]cty.Type{}
		for _, it := range x.Items {
			if len(it.KeyExpr.Variables()) > 0 {
				return unknown
			}
			ke, ok := it.KeyExpr.(*hclsyntax.ObjectConsKeyExpr)
			if !ok {
				return unknown
			}
			key, ok := staticObjectKey(ke)
			if !ok {
				return unknown
			}
			v := sub(it.ValueExpr)
			if !v.Safe {
				return unknown
			}
			attrs[key] = v.Type
		}
		return facts{Type: cty.Object(attrs), NonNull: true, Safe: true}
	case *hclsyntax.TupleConsExpr:
		types := make([]cty.Type, len(x.Exprs))
		for i, item := range x.Exprs {
			f := sub(item)
			if !f.Safe {
				return unknown
			}
			types[i] = f.Type
		}
		return facts{Type: cty.Tuple(types), NonNull: true, Safe: true}
	case *hclsyntax.FunctionCallExpr:
		name := strings.TrimPrefix(x.Name, "core::")
		if len(x.Args) == 1 && !x.ExpandFinal {
			arg := sub(x.Args[0])
			switch name {
			case "sensitive":
				return arg
			case "tostring", "tonumber", "tobool":
				if arg.Type.IsPrimitiveType() && (name == "tostring" || name == "tonumber" && arg.Type == cty.Number || name == "tobool" && arg.Type == cty.Bool) {
					arg.Type = map[string]cty.Type{"tostring": cty.String, "tonumber": cty.Number, "tobool": cty.Bool}[name]
					return arg
				}
			case "length":
				if arg.NonNull && (arg.Type.IsCollectionType() || arg.Type == cty.String || arg.Type.IsTupleType() || arg.Type.IsObjectType()) {
					return facts{Safe: arg.Safe, NonNull: true, Type: cty.Number}
				}
			}
		}
	case *hclsyntax.ScopeTraversalExpr:
		tr := x.Traversal
		if len(tr) < 2 {
			return unknown
		}
		a, ok := tr[1].(hcl.TraverseAttr)
		if !ok {
			return unknown
		}
		root := tr.RootName()
		var f facts
		steps := tr[2:]
		switch root {
		case "var", "local":
			d := m.items[root+"."+a.Name]
			if d == nil || !d.done || d.val == cty.NilVal || d.invalid {
				return unknown
			}
			f = valueFacts(d.val)
			f.defaults = d.defaults
			f.NonNull = f.NonNull || d.nonNull
			f.NonEmpty = f.NonEmpty || d.nonEmpty
			if root == "local" && !d.val.IsKnown() {
				inner := sub(d.expr)
				f.NonNull = f.NonNull || inner.NonNull
				f.defaults = inner.defaults
			}
		case "module":
			// A successfully evaluated, unexpanded module exports an object. Its
			// declared output exists even when that output contains an unknown or null.
			d := m.items["module."+a.Name]
			if d == nil || d.block == nil || d.invalid || !d.done || len(steps) == 0 || !d.val.Type().IsObjectType() {
				return unknown
			}
			attrs := attributes(d.block.Body)
			if attrs["for_each"] != nil || attrs["count"] != nil {
				return unknown
			}
			output, ok := steps[0].(hcl.TraverseAttr)
			if !ok || !d.val.Type().HasAttribute(output.Name) {
				return unknown
			}
			f = valueFacts(d.val.GetAttr(output.Name))
			steps = steps[1:]
		case "each", "count":
			if ctx == nil {
				return unknown
			}
			obj, ok := ctx.Variables[root]
			if !ok || !obj.Type().IsObjectType() || !obj.Type().HasAttribute(a.Name) {
				return unknown
			}
			f = valueFacts(obj.GetAttr(a.Name))
			if a.Name == "key" || a.Name == "index" {
				f.NonNull = true
			}
		default:
			return unknown
		}
		for _, step := range steps {
			if !f.NonNull {
				return unknown
			}
			var key string
			switch t := step.(type) {
			case hcl.TraverseAttr:
				key = t.Name
			case hcl.TraverseIndex:
				if t.Key.IsNull() || !t.Key.IsKnown() || t.Key.IsMarked() {
					return unknown
				}
				if t.Key.Type() == cty.Number && f.Type.IsTupleType() {
					i, acc := t.Key.AsBigFloat().Int64()
					if acc != 0 || i < 0 || i >= int64(f.Type.Length()) {
						return unknown
					}
					f = facts{Safe: f.Safe, Type: f.Type.TupleElementType(int(i))}
					continue
				}
				if t.Key.Type() != cty.String {
					return unknown
				}
				key = t.Key.AsString()
			default:
				return unknown
			}
			if !f.Type.IsObjectType() || !f.Type.HasAttribute(key) {
				return unknown
			}
			child := facts{Safe: f.Safe, Type: f.Type.AttributeType(key)}
			if f.defaults != nil {
				if def, ok := f.defaults.DefaultValues[key]; ok && !def.IsNull() {
					child.NonNull = true
				}
				child.defaults = f.defaults.Children[key]
			}
			f = child
		}
		return f
	}
	return unknown
}

func staticObjectKey(e *hclsyntax.ObjectConsKeyExpr) (string, bool) {
	if e.ForceNonLiteral {
		return "", false
	}
	if id := hcl.ExprAsKeyword(e.Wrapped); id != "" {
		return id, true
	}
	if t, ok := e.Wrapped.(*hclsyntax.TemplateExpr); ok && t.IsStringLiteral() {
		v, _ := t.Value(nil)
		return v.AsString(), true
	}
	return "", false
}
