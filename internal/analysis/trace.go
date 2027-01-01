package analysis

import (
	"slices"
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
	each := m.attributesOf(m.current.block.Body)["for_each"]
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
		rest := "." + field // Below the value of the loop.
		if obj, ok := v.(*hclsyntax.ObjectConsExpr); ok {
			for _, it := range slices.Backward(obj.Items) { // The last of equal keys wins.
				key, ds := it.KeyExpr.Value(nil)
				if !ds.HasErrors() && key.RawEquals(cty.StringVal(field)) {
					v, rest = it.ValueExpr, ""
					break
				}
			}
		}
		if p := attrPath(v); strings.HasPrefix(p, f.ValVar+".") {
			field = strings.TrimPrefix(p, f.ValVar+".") + rest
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
	var p strings.Builder
	p.WriteString(tr.RootName())
	for _, step := range tr[1:] {
		a, ok := step.(hcl.TraverseAttr)
		if !ok {
			return ""
		}
		p.WriteString("." + a.Name)
	}
	return p.String()
}
func (m *module) origin(e hcl.Expression, scope bindings) (hcl.Range, []hcl.Range, bool) {
	var in input
	var via []hcl.Range
	var steps []cty.Value
	if path, ok := strings.CutPrefix(attrPath(e), "var."); ok {
		if _, shadowed := scope["var"]; shadowed {
			return hcl.Range{}, nil, false
		}
		parts := strings.Split(path, ".")
		var found bool
		in, found = m.inputs[parts[0]]
		if !found {
			return hcl.Range{}, nil, false
		}
		for _, part := range parts[1:] {
			steps = append(steps, cty.StringVal(part))
		}
	} else {
		name, field, positions := m.projection(e, true)
		var found bool
		in, found = m.inputs[name]
		each, bound := scope["each"]
		if !found || !bound {
			return hcl.Range{}, nil, false
		}
		key := each.GetAttr("key")
		if !key.IsKnown() || key.IsMarked() {
			return hcl.Range{}, nil, false
		}
		via = positions
		steps = append(steps, key)
		for part := range strings.SplitSeq(field, ".") {
			steps = append(steps, cty.StringVal(part))
		}
	}
	// Continue through direct parent assignments while retaining the call sites.
	for parent := m.parent; parent != nil; parent = parent.parent {
		path, ok := strings.CutPrefix(attrPath(in.expr), "var.")
		if !ok {
			break
		}
		parts := strings.Split(path, ".")
		upstream, ok := parent.inputs[parts[0]]
		if !ok {
			break
		}
		via = append(via, in.r)
		in = upstream
		var prefix []cty.Value
		for _, part := range parts[1:] {
			prefix = append(prefix, cty.StringVal(part))
		}
		steps = append(prefix, steps...)
	}
	cur := in.expr
	if cur == nil {
		return in.r, via, true
	}
	for _, wanted := range steps {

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
func (m *module) checkBounds(e hcl.Expression) (scalarDomain, []hcl.Range) {
	name, field, via := m.projection(e, false)
	if _, set := m.inputs[name]; set {
		return scalarDomain{}, nil
	}
	d := m.items["var."+name]
	if d == nil || d.block == nil || !d.done || d.invalid || d.val.IsKnown() || d.val.ContainsMarked() || !d.val.Type().IsMapType() {
		return scalarDomain{}, nil
	}
	typ := d.val.Type().ElementType()
	for part := range strings.SplitSeq(field, ".") {
		if !typ.IsObjectType() || !typ.HasAttribute(part) {
			return scalarDomain{}, nil
		}
		typ = typ.AttributeType(part)
	}
	if typ != cty.Number && typ != cty.String {
		return scalarDomain{}, nil
	}
	domain := newDomain("")
	for _, b := range m.blocksOf(d.block.Body, "validation") {
		a := m.attributesOf(b.Body)["condition"]
		if a == nil {
			return scalarDomain{}, nil
		}
		call, ok := a.Expr.(*hclsyntax.FunctionCallExpr)
		if !ok || call.Name != "alltrue" || call.ExpandFinal || len(call.Args) != 1 {
			return scalarDomain{}, nil
		}
		f, ok := call.Args[0].(*hclsyntax.ForExpr)
		if !ok || f.CondExpr != nil || f.KeyExpr != nil {
			return scalarDomain{}, nil
		}
		src := f.CollExpr
		if values, ok := src.(*hclsyntax.FunctionCallExpr); ok && values.Name == "values" && !values.ExpandFinal && len(values.Args) == 1 {
			src = values.Args[0]
		}
		if attrPath(src) != "var."+name {
			return scalarDomain{}, nil
		}
		domain.path = f.ValVar + "." + field
		if !domain.intersect(f.ValExpr, typ) {
			return scalarDomain{}, nil
		}
	}
	return domain, via
}
