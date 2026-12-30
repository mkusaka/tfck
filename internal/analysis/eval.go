package analysis

import (
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
	"strings"
)

type bindings map[string]cty.Value

func attributes(body hcl.Body) hcl.Attributes {
	a, _ := body.JustAttributes()
	return a
}
func blocks(body hcl.Body, name string) hcl.Blocks {
	c, _, _ := body.PartialContent(&hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{{Type: name}}})
	if c == nil {
		return nil
	}
	return c.Blocks
}
func (m *module) context(e hcl.Expression, vars bindings) *hcl.EvalContext {
	ctx := m.base.NewChild()
	ctx.Variables = map[string]cty.Value{}
	roots := map[string]map[string]cty.Value{}
	data := map[string]map[string]cty.Value{}
	for _, tr := range e.Variables() {
		root := tr.RootName()
		if _, ok := vars[root]; ok || len(tr) < 2 || root == "terraform" || root == "path" {
			continue
		}
		a, ok := tr[1].(hcl.TraverseAttr)
		if !ok {
			continue
		}
		key := root + "." + a.Name
		if root == "data" && len(tr) > 2 {
			n, ok := tr[2].(hcl.TraverseAttr)
			if !ok {
				continue
			}
			if data[a.Name] == nil {
				data[a.Name] = bindings{}
			}
			data[a.Name][n.Name] = m.resolve(key + "." + n.Name)
			if m.items[key+"."+n.Name] == nil {
				m.add("TFCK_REFERENCE", "error", "Undeclared data source", tr.SourceRange())
			}
			continue
		}
		if roots[root] == nil {
			roots[root] = bindings{}
		}
		if m.items[key] != nil {
			roots[root][a.Name] = m.resolve(key)
		}
	}
	for k, v := range roots {
		ctx.Variables[k] = cty.ObjectVal(v)
	}
	if len(data) > 0 {
		d := bindings{}
		for k, v := range data {
			d[k] = cty.ObjectVal(v)
		}
		ctx.Variables["data"] = cty.ObjectVal(d)
	}
	for k, v := range vars {
		ctx.Variables[k] = v
	}
	return ctx
}
func (m *module) eval(e hcl.Expression, vars bindings) (result cty.Value) {
	defer func() {
		if recover() != nil {
			m.add("TFCK_EVAL", "deferred", "Expression evaluation unavailable", e.Range())
			result = cty.DynamicVal
		}
	}()
	if literal, ok := e.(*hclsyntax.LiteralValueExpr); ok {
		return literal.Val
	}
	ctx := m.context(e, vars)
	m.fallback(e, ctx)
	m.checkNullUse(e, ctx)
	if m.Strict {
		strictKeys(m, e, ctx)
	}
	v, ds := e.Value(ctx)
	if ds.HasErrors() {
		for _, d := range ds {
			if d.Summary == "Unsupported attribute" && d.Subject != nil {
				if each, ok := vars["each"]; ok && each.Type().IsObjectType() {
					value := each.GetAttr("value")
					if value.Type().IsObjectType() && !value.ContainsMarked() {
						for _, name := range sorted(value.Type().AttributeTypes()) {
							if strings.Contains(d.Detail, "Did you mean \""+name+"\"") && hclsyntax.ValidIdentifier(name) {
								m.add("TFCK_ATTRIBUTE", "error", "Unsupported attribute. Did you mean "+name+"?", *d.Subject)
								goto next
							}
						}
					}
				}
			}
			m.diags(hcl.Diagnostics{d})
		next:
		}
		return cty.DynamicVal
	}
	if !v.IsKnown() && v.Type() == cty.DynamicPseudoType {
		if call, ok := e.(*hclsyntax.FunctionCallExpr); ok && strings.TrimPrefix(call.Name, "core::") == "try" && !call.ExpandFinal && len(call.Args) > 0 {
			f := m.fact(call.Args[0], ctx)
			if f.Safe && f.Type != cty.DynamicPseudoType {
				u, ds := call.Args[0].Value(ctx)
				if !ds.HasErrors() {
					return u.WithMarks(v.Marks())
				}
			}
		}
		if f, ok := e.(*hclsyntax.ForExpr); ok {
			coll, _ := f.CollExpr.Value(ctx)
			u, marks := coll.Unmark()
			if u.Type().IsCollectionType() {
				inner := ctx.NewChild()
				inner.Variables = bindings{f.ValVar: cty.UnknownVal(u.Type().ElementType())}
				if f.KeyVar != "" {
					kt := cty.String
					if u.Type().IsListType() {
						kt = cty.Number
					} else if u.Type().IsSetType() {
						kt = u.Type().ElementType()
					}
					inner.Variables[f.KeyVar] = cty.UnknownVal(kt)
				}
				sample, ds := f.ValExpr.Value(inner)
				m.possible++
				m.diags(ds)
				m.possible--
				vt := sample.Type()
				if f.Group {
					vt = cty.List(vt)
				}
				if f.KeyExpr != nil {
					vt = cty.Map(vt)
				} else {
					vt = cty.List(vt)
				}
				return cty.UnknownVal(vt).WithMarks(marks, v.Marks(), sample.Marks())
			}
		}
	}
	return v
}
func strictKeys(m *module, e hcl.Expression, ctx *hcl.EvalContext) {
	obj, ok := e.(*hclsyntax.ObjectConsExpr)
	if !ok {
		return
	}
	seen := map[string]bool{}
	for _, item := range obj.Items {
		k, ds := item.KeyExpr.Value(ctx)
		if ds.HasErrors() || k.IsMarked() || !k.IsKnown() || k.IsNull() || k.Type() != cty.String {
			continue
		}
		if seen[k.AsString()] {
			m.add("TFCK_DUPLICATE_KEY", "error", "Duplicate object key", item.KeyExpr.Range())
		}
		seen[k.AsString()] = true
		strictKeys(m, item.ValueExpr, ctx)
	}
}
func (m *module) variable(b *hcl.Block, d *decl) cty.Value {
	attrs := attributes(b.Body)
	typ := cty.DynamicPseudoType
	var defs *typeexpr.Defaults
	if a := attrs["type"]; a != nil {
		var ds hcl.Diagnostics
		typ, defs, ds = typeexpr.TypeConstraintWithDefaults(a.Expr)
		m.diags(ds)
		if ds.HasErrors() {
			typ = cty.DynamicPseudoType
		}
	}
	flag := func(k string, fallback bool) bool {
		if a := attrs[k]; a != nil {
			v, _ := a.Expr.Value(nil)
			if v.Type() == cty.Bool && v.IsKnown() && !v.IsNull() {
				return v.True()
			}
		}
		return fallback
	}
	nullable := flag("nullable", true)
	d.defaults = defs
	d.nonNull = !nullable
	if a := attrs["nullable"]; a != nil {
		raw, ds := a.Expr.Value(nil)
		if ds.HasErrors() || raw.IsNull() || !raw.IsKnown() || raw.Type() != cty.Bool {
			m.add("TFCK_NULLABLE", "error", "nullable must be a constant boolean", a.Expr.Range())
		}
	}
	coerce := func(in input) cty.Value {
		v := in.v
		if v.IsNull() && !nullable {
			m.add("TFCK_NULL", "error", "Variable cannot be null", in.r)
			return cty.UnknownVal(typ)
		}
		if m.Strict && typ.IsObjectType() && v.Type().IsObjectType() {
			if _, ok := in.expr.(*hclsyntax.ObjectConsExpr); ok {
				for key := range v.Type().AttributeTypes() {
					if !typ.HasAttribute(key) {
						m.add("TFCK_EXTRA", "error", "Unexpected literal object attribute", in.r)
					}
				}
			}
		}
		if defs != nil && !v.IsNull() {
			v = defs.Apply(v)
		}
		out, err := convert.Convert(v, typ)
		if err != nil {
			m.add("TFCK_TYPE", "error", "Input does not match type constraint", in.r, b.DefRange)
			return cty.UnknownVal(typ)
		}
		if m.Strict && v.Type().IsPrimitiveType() && !v.IsNull() && !v.Type().Equals(out.Type()) {
			m.add("TFCK_COERCE", "warning", "Implicit primitive conversion", in.r)
		}
		return out
	}
	v := cty.UnknownVal(typ)
	def := attrs["default"]
	var fallback cty.Value
	if def != nil {
		val, ds := def.Expr.Value(nil)
		m.diags(ds)
		fallback = coerce(input{val, def.Expr.Range(), def.Expr})
		if !nullable && !val.IsNull() && !ds.HasErrors() && fallback.IsKnown() {
			m.add("TFCK_DEFAULT_NON_NULL", "warning", "This non-nullable input has a default. Omission and explicit null both select it. Remove the default if callers must supply a value.", def.Expr.Range(), attrs["nullable"].Range)
		}
	}
	in, ok := m.inputs[b.Labels[0]]
	if ok && in.v.IsNull() && def != nil && !fallback.IsNull() && fallback.IsKnown() {
		if nullable {
			m.add("TFCK_OVERRIDE_DEFAULT", "warning", "Explicit null overrides the declared default", in.r, def.Expr.Range())
		} else {
			m.add("TFCK_NULL_DEFAULT", "warning", "Explicit null selects the declared default", in.r, def.Expr.Range())
		}
	}
	if ok || m.Concrete || m.parent != nil {
		switch {
		case useDefault(ok, ok && in.v.IsNull(), nullable, def != nil):
			v = fallback
		case ok:
			v = coerce(in)
		default:
			m.add("TFCK_REQUIRED", "error", "Missing required input", b.DefRange)
		}
	}
	if !nullable && !v.IsKnown() && v.Type() != cty.DynamicPseudoType {
		raw, marks := v.Unmark()
		v = raw.RefineNotNull().WithMarks(marks)
	}
	for _, mark := range []string{"sensitive", "ephemeral"} {
		if flag(mark, false) {
			v = v.Mark(mark)
		}
	}
	d.val = v
	d.done = true
	m.conditions(b.Body, "validation", nil)
	return v
}
func (m *module) conditions(body hcl.Body, name string, vars bindings) {
	for _, b := range blocks(body, name) {
		a := attributes(b.Body)["condition"]
		if a == nil {
			m.add("TFCK_REQUIRED", "error", "Missing condition", b.DefRange)
			continue
		}
		v, _ := m.eval(a.Expr, vars).Unmark()
		if !v.IsKnown() {
			m.add("TFCK_CONDITION", "deferred", "Condition needs additional inputs", a.Expr.Range())
			continue
		}
		if v.Type() != cty.Bool || v.IsNull() || !v.True() {
			level := "error"
			if name == "assert" {
				level = "warning"
			}
			m.add("TFCK_CONDITION", level, "Failed "+name, a.Expr.Range())
		}
	}
}
