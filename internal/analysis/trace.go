package analysis

import (
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"strings"
)

// Follow only key-preserving projections. A wrong source location is worse than
// keeping the assignment as the primary location.
func (m *module) projection(e hcl.Expression) (string, string, []hcl.Range) {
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
		if !ok || f.Group || f.KeyVar == "" || f.KeyExpr == nil || attrPath(f.KeyExpr) != f.KeyVar {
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
	name, field, via := m.projection(e)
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
func (m *module) checkBounds(resource, k string, e hcl.Expression, scope bindings) {
	name, field, via := m.projection(e)
	d := m.items["var."+name]
	if d == nil || d.block == nil || len(m.inputs) > 0 {
		return
	}
	for _, b := range blocks(d.block.Body, "validation") {
		a := attributes(b.Body)["condition"]
		if a == nil {
			continue
		}
		call, ok := a.Expr.(*hclsyntax.FunctionCallExpr)
		if !ok || call.Name != "alltrue" || len(call.Args) != 1 {
			continue
		}
		f, ok := call.Args[0].(*hclsyntax.ForExpr)
		if !ok || f.CondExpr != nil {
			continue
		}
		src := f.CollExpr
		if values, ok := src.(*hclsyntax.FunctionCallExpr); ok && values.Name == "values" && len(values.Args) == 1 {
			src = values.Args[0]
		}
		if attrPath(src) != "var."+name {
			continue
		}
		var inspect func(hclsyntax.Expression)
		inspect = func(x hclsyntax.Expression) {
			op, ok := x.(*hclsyntax.BinaryOpExpr)
			if !ok {
				return
			}
			if op.Op == hclsyntax.OpLogicalAnd {
				inspect(op.LHS)
				inspect(op.RHS)
				return
			}
			if attrPath(op.LHS) != f.ValVar+"."+field {
				return
			}
			val, ds := op.RHS.Value(nil)
			if ds.HasErrors() || !val.IsKnown() || val.IsNull() || val.Type() != cty.Number {
				return
			}
			n, acc := val.AsBigFloat().Int64()
			if acc != 0 {
				return
			}
			for _, c := range m.Provider.Constraints(resource, k) {
				if c.Kind != "integer_range" {
					continue
				}
				if op.Op == hclsyntax.OpLessThanOrEqual && n > c.Max || op.Op == hclsyntax.OpGreaterThanOrEqual && n < c.Min {
					m.add("TFCK_RANGE", "warning", "Validation bound extends beyond provider range", op.Range(), append(via, e.Range())...)
				}
			}
		}
		inspect(f.ValExpr)
	}
}
