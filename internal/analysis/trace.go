package analysis

import (
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// Follow only key-preserving projections. A wrong source location is worse than
// keeping the assignment as the primary location.
func (m *module) projection(e hcl.Expression, allowFilter bool) (string, string, []hcl.Range) {
	if m.current == nil || m.current.block == nil {
		return "", "", nil
	}
	each := attributes(m.current.block.Body)["for_each"]
	if each == nil {
		return "", "", nil
	}
	src := each.Expr
	var via []hcl.Range
	field := attrPath(e)
	if !strings.HasPrefix(field, "each.value.") {
		return "", "", nil
	}
	field = strings.TrimPrefix(field, "each.value.")
	for range 16 {
		if path := attrPath(src); strings.HasPrefix(path, "var.") {
			return strings.TrimPrefix(path, "var."), field, via
		} else if strings.HasPrefix(path, "local.") && m.items[path] != nil {
			src = m.items[path].expr
			via = append(via, src.Range())
			continue
		}
		f, ok := src.(*hclsyntax.ForExpr)
		if !ok || !allowFilter && f.CondExpr != nil || f.Group || f.KeyVar == "" || f.KeyExpr == nil || attrPath(f.KeyExpr) != f.KeyVar {
			return "", "", nil
		}
		v := f.ValExpr
		if obj, ok := v.(*hclsyntax.ObjectConsExpr); ok {
			for _, it := range obj.Items {
				key, ds := it.KeyExpr.Value(nil)
				if !ds.HasErrors() && key.RawEquals(cty.StringVal(field)) {
					v = it.ValueExpr
					break
				}
			}
		}
		if p := attrPath(v); strings.HasPrefix(p, f.ValVar+".") {
			field = strings.TrimPrefix(p, f.ValVar+".")
		} else if p != f.ValVar {
			return "", "", nil
		}
		src = f.CollExpr
	}
	return "", "", nil
}
func attrPath(e hcl.Expression) string {
	if e == nil {
		return ""
	}
	tr, ds := hcl.AbsTraversalForExpr(e)
	if ds.HasErrors() || len(tr) == 0 {
		return ""
	}
	p := tr.RootName()
	for _, step := range tr[1:] {
		a, ok := step.(hcl.TraverseAttr)
		if !ok {
			return ""
		}
		p += "." + a.Name
	}
	return p
}
func (m *module) origin(e hcl.Expression, scope bindings) (hcl.Range, []hcl.Range, bool) {
	if name, ok := strings.CutPrefix(attrPath(e), "var."); ok {
		in, found := m.inputs[name]
		return in.r, nil, found
	}
	name, field, via := m.projection(e, true)
	in, ok := m.inputs[name]
	if !ok {
		return hcl.Range{}, nil, false
	}
	key := scope["each"].GetAttr("key")
	if !key.IsKnown() || key.IsMarked() {
		return hcl.Range{}, nil, false
	}
	cur := in.expr
	for _, wanted := range []cty.Value{key, cty.StringVal(field)} {
		if cur == nil {
			return in.r, via, true
		}
		items, ds := hcl.ExprMap(cur)
		if ds.HasErrors() {
			return cur.Range(), via, true
		}
		var next hcl.Expression
		for _, pair := range items {
			k, _ := pair.Key.Value(nil)
			if k.RawEquals(wanted) {
				next = pair.Value
			}
		}
		if next == nil {
			return cur.Range(), via, true
		}
		cur = next
	}
	return cur.Range(), via, true
}

// checkBounds follows a projected map field through alltrue validations.
// Each comprehension may bind the same field under a different local name.
func (m *module) checkBounds(resource, k string, e hcl.Expression, _ bindings) {
	if m.Concrete || m.parent != nil || m.Provider == nil {
		return
	}
	rules := m.Provider.Constraints(resource, k)
	if len(rules) == 0 || !strings.HasPrefix(attrPath(e), "each.value.") {
		return
	}
	name, field, via := m.projection(e, false)
	if _, set := m.inputs[name]; set {
		return
	}
	d := m.items["var."+name]
	if d == nil || d.block == nil || !d.done || d.invalid || d.val.IsKnown() || !d.val.Type().IsMapType() {
		return
	}
	typ := d.val.Type().ElementType()
	for part := range strings.SplitSeq(field, ".") {
		if !typ.IsObjectType() || !typ.HasAttribute(part) {
			return
		}
		typ = typ.AttributeType(part)
	}
	if typ != cty.Number && typ != cty.String {
		return
	}
	domain := newDomain("")
	for _, b := range blocks(d.block.Body, "validation") {
		a := attributes(b.Body)["condition"]
		if a == nil {
			return
		}
		call, ok := a.Expr.(*hclsyntax.FunctionCallExpr)
		if !ok || call.Name != "alltrue" || call.ExpandFinal || len(call.Args) != 1 {
			return
		}
		f, ok := call.Args[0].(*hclsyntax.ForExpr)
		if !ok || f.CondExpr != nil || f.KeyExpr != nil {
			return
		}
		src := f.CollExpr
		if values, ok := src.(*hclsyntax.FunctionCallExpr); ok && values.Name == "values" && !values.ExpandFinal && len(values.Args) == 1 {
			src = values.Args[0]
		}
		if attrPath(src) != "var."+name {
			return
		}
		domain.path = f.ValVar + "." + field
		if !domain.intersect(f.ValExpr, typ) {
			return
		}
	}
	m.compareDomain(domain, rules, append(via, e.Range())...)
}
