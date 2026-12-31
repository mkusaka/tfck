package analysis

import (
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// Infer postconditions for accepted inputs only. Never assume a validation's
// result while checking the same variable. An OR does not entail either side.
func (m *module) acceptedInputs(b *hcl.Block, d *decl) {
	if d.val.IsKnown() || d.val.Type() == cty.DynamicPseudoType {
		return
	}
	name := "var." + b.Labels[0]
	var visit func(hcl.Expression)
	visit = func(e hcl.Expression) {
		switch x := e.(type) {
		case *hclsyntax.ParenthesesExpr:
			visit(x.Expression)
		case *hclsyntax.BinaryOpExpr:
			if x.Op == hclsyntax.OpLogicalAnd {
				visit(x.LHS)
				visit(x.RHS)
				return
			}
			if x.Op != hclsyntax.OpNotEqual {
				return
			}
			a, other := x.LHS, x.RHS
			if attrPath(a) != name {
				a, other = other, a
			}
			if attrPath(a) != name {
				return
			}
			switch v := other.(type) {
			case *hclsyntax.LiteralValueExpr:
				if v.Val.IsNull() {
					d.nonNull = true
				}
			case *hclsyntax.TemplateExpr:
				if d.val.Type() == cty.String && v.IsStringLiteral() {
					str, _ := v.Value(nil)
					if str.RawEquals(cty.StringVal("")) {
						d.nonEmpty = true
					}
				}
			}
		}
	}
	for _, block := range m.blocksOf(b.Body, "validation") {
		if a := m.attributesOf(block.Body)["condition"]; a != nil {
			visit(a.Expr)
		}
	}
	if d.nonNull {
		u, marks := d.val.Unmark()
		d.val = u.RefineNotNull().WithMarks(marks)
	}
}
