package analysis

import (
	"maps"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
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
	return m.factsAt(e, ctx, 0, false)
}
func (m *module) factsAt(e hcl.Expression, ctx *hcl.EvalContext, depth int, advice bool) facts {
	unknown := facts{Type: cty.DynamicPseudoType}
	if depth > 24 || e == nil {
		return unknown
	}
	sub := func(x hcl.Expression) facts { return m.factsAt(x, ctx, depth+1, advice) }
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
			ignoreDefaults := advice && m.Concrete && m.parent == nil
			if ignoreDefaults && root == "local" {
				f = sub(d.expr)
			} else if ignoreDefaults && d.origin == "default" {
				f = facts{Safe: true, Type: d.exact}
			} else {
				f = valueFacts(d.val)
			}
			if root == "var" {
				f.defaults = d.defaults
			}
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
			if d == nil || d.invalid || len(steps) == 0 {
				return unknown
			}
			child := m.calls[a.Name].singleChild()
			if child == nil {
				return unknown
			}
			out := child.items["output."+traversalName(steps[0])]
			if out == nil || !out.done || out.invalid {
				return unknown
			}
			f = valueFacts(out.val)
			steps = steps[1:]
		case "each", "count":
			if ctx == nil {
				return unknown
			}
			obj, ok := ctx.Variables[root]
			if !ok || !obj.Type().IsObjectType() || !obj.Type().HasAttribute(a.Name) {
				return unknown
			}
			if advice && root == "each" {
				// A single instance does not prove shape or nullability for other instances.
				f = facts{Safe: true, Type: cty.DynamicPseudoType}
				if a.Name == "key" {
					f.Type = cty.String
				}
			} else {
				f = valueFacts(obj.GetAttr(a.Name))
			}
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

// exactType uses declarations and syntax, not the shape of the value from one
// evaluation. In particular, any, jsondecode, and mixed conditional shapes
// cannot establish that an attribute is absent.
func (m *module) exactType(e hcl.Expression, scope map[string]cty.Type, depth int) cty.Type {
	unknown := cty.DynamicPseudoType
	if depth > 24 {
		return unknown
	}
	sub := func(x hcl.Expression) cty.Type { return m.exactType(x, scope, depth+1) }
	switch x := unparen(e).(type) {
	case *hclsyntax.ScopeTraversalExpr:
		t, steps := m.exactRoot(x.Traversal, scope)
		return traversedType(t, steps)
	case *hclsyntax.RelativeTraversalExpr:
		return traversedType(sub(x.Source), x.Traversal)
	case *hclsyntax.IndexExpr:
		t := sub(x.Collection)
		if k := literal(unparen(x.Key)); k != nil {
			return traversedType(t, hcl.Traversal{hcl.TraverseIndex{Key: k.Val}})
		}
		if t.IsMapType() || t.IsListType() {
			return t.ElementType()
		}
	case *hclsyntax.ObjectConsExpr:
		attrs := make(map[string]cty.Type, len(x.Items))
		for _, it := range x.Items {
			k, ok := staticObjectKey(it.KeyExpr.(*hclsyntax.ObjectConsKeyExpr))
			if !ok {
				return unknown
			}
			attrs[k] = sub(it.ValueExpr)
		}
		return cty.Object(attrs)
	case *hclsyntax.TupleConsExpr:
		types := make([]cty.Type, len(x.Exprs))
		for i, item := range x.Exprs {
			types[i] = sub(item)
		}
		return cty.Tuple(types)
	case *hclsyntax.ForExpr:
		t := m.exactType(x.ValExpr, forTypes(x, sub(x.CollExpr), scope), depth+1)
		if x.KeyExpr == nil {
			return cty.List(t)
		}
		if x.Group {
			t = cty.List(t)
		}
		return cty.Map(t)
	case *hclsyntax.ConditionalExpr:
		a, b := sub(x.TrueResult), sub(x.FalseResult)
		if a.Equals(b) && !a.HasDynamicTypes() {
			return a
		}
		if a.IsPrimitiveType() && b.IsPrimitiveType() {
			if t, _ := convert.UnifyUnsafe([]cty.Type{a, b}); t != cty.NilType {
				return t
			}
		}
	case *hclsyntax.LiteralValueExpr:
		if !x.Val.IsNull() {
			return x.Val.Type()
		}
	case *hclsyntax.TemplateExpr:
		return cty.String
	case *hclsyntax.TemplateWrapExpr:
		return sub(x.Wrapped)
	case *hclsyntax.BinaryOpExpr:
		return x.Op.Type
	case *hclsyntax.UnaryOpExpr:
		return x.Op.Type
	case *hclsyntax.FunctionCallExpr:
		if len(x.Args) == 1 && !x.ExpandFinal {
			if lit := literal(unparen(x.Args[0])); lit != nil && lit.Val.IsNull() {
				return unknown
			}
			switch strings.TrimPrefix(x.Name, "core::") {
			case "values":
				return cty.List(iteratedType(sub(x.Args[0])))
			case "tostring":
				return cty.String
			case "tonumber":
				return cty.Number
			case "tobool":
				return cty.Bool
			}
		}
	}
	return unknown
}

func (m *module) exactRoot(tr hcl.Traversal, scope map[string]cty.Type) (cty.Type, hcl.Traversal) {
	root, steps := tr.RootName(), tr[1:]
	if t, ok := scope[root]; ok {
		return t, steps
	}
	if len(steps) > 0 && (root == "var" || root == "local" || root == "module") {
		if a, ok := steps[0].(hcl.TraverseAttr); ok {
			key := root + "." + a.Name
			d := m.items[key]
			steps = steps[1:]
			if root == "module" && d != nil && !d.invalid && len(steps) > 0 {
				if child := m.calls[a.Name].singleChild(); child != nil {
					if out := child.items["output."+traversalName(steps[0])]; out != nil {
						if !out.done || out.invalid || out.val.ContainsMarked() || out.exact == cty.NilType {
							return cty.DynamicPseudoType, nil
						}
						return out.exact, steps[1:]
					}
				}
			}
			if d != nil && d.done && !d.invalid && d.exact != cty.NilType {
				return d.exact, steps
			}
		}
	}
	return cty.DynamicPseudoType, nil
}

func unparen(e hcl.Expression) hcl.Expression {
	for {
		p, ok := e.(*hclsyntax.ParenthesesExpr)
		if !ok {
			return e
		}
		e = p.Expression
	}
}

func traversedType(t cty.Type, tr hcl.Traversal) cty.Type {
	if t == cty.NilType || t == cty.DynamicPseudoType {
		return cty.DynamicPseudoType
	}
	v, ds := tr.TraverseRel(cty.UnknownVal(t))
	if ds.HasErrors() {
		return cty.DynamicPseudoType
	}
	return v.Type()
}

func iteratedType(t cty.Type) cty.Type {
	if t.IsCollectionType() {
		return t.ElementType()
	}
	elem := cty.NilType
	accept := func(candidate cty.Type) bool {
		if elem == cty.NilType {
			elem = candidate
		}
		return elem.Equals(candidate)
	}
	if t.IsObjectType() {
		for _, child := range t.AttributeTypes() {
			if !accept(child) {
				return cty.DynamicPseudoType
			}
		}
	} else if t.IsTupleType() {
		for _, child := range t.TupleElementTypes() {
			if !accept(child) {
				return cty.DynamicPseudoType
			}
		}
	}
	if elem == cty.NilType {
		return cty.DynamicPseudoType
	}
	return elem
}

func forTypes(x *hclsyntax.ForExpr, t cty.Type, outer map[string]cty.Type) map[string]cty.Type {
	inner := make(map[string]cty.Type, len(outer)+2)
	maps.Copy(inner, outer)
	if x.KeyVar != "" {
		key := cty.DynamicPseudoType
		switch {
		case t.IsTupleType(), t.IsListType():
			key = cty.Number
		case t.IsObjectType(), t.IsMapType():
			key = cty.String
		case t.IsSetType():
			key = t.ElementType()
		}
		inner[x.KeyVar] = key
	}
	inner[x.ValVar] = iteratedType(t)
	return inner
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
