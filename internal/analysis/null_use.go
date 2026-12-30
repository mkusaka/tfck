package analysis

import (
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// Check only evaluated operands. Conditional branches, short-circuit RHSs
// and lazy arguments need path facts, so do not descend into them blindly.
func (m *module) checkNullUse(e hcl.Expression, ctx *hcl.EvalContext) {
	warn := func(arg hcl.Expression) {
		if !m.Strict || !strings.HasPrefix(attrPath(arg), "var.") {
			return
		}
		f := m.fact(arg, ctx)
		if !f.Safe || f.NonNull || f.Null {
			return
		}
		m.possible++
		m.add("TFCK_NULL_USE", "warning", "This operation needs a non-null value. Guard the input or enforce a non-null contract.", arg.Range())
		m.possible--
	}
	switch x := e.(type) {
	case *hclsyntax.ParenthesesExpr:
		m.checkNullUse(x.Expression, ctx)
	case *hclsyntax.ScopeTraversalExpr:
		if len(x.Traversal) > 2 {
			tr := x.Traversal[:len(x.Traversal)-1]
			warn(&hclsyntax.ScopeTraversalExpr{Traversal: tr, SrcRange: tr.SourceRange()})
		}
	case *hclsyntax.FunctionCallExpr:
		if len(x.Args) == 0 || x.ExpandFinal {
			return
		}
		switch strings.TrimPrefix(x.Name, "core::") {
		case "length", "keys", "values", "flatten", "distinct", "reverse", "sort", "compact", "lower", "upper", "trimspace", "split", "join", "concat", "contains", "setunion", "lookup", "zipmap", "sum", "one", "alltrue", "anytrue":
			warn(x.Args[0])
		}
	case *hclsyntax.ForExpr:
		warn(x.CollExpr)
	case *hclsyntax.IndexExpr:
		warn(x.Collection)
		warn(x.Key)
	case *hclsyntax.ConditionalExpr:
		warn(x.Condition)
	case *hclsyntax.BinaryOpExpr:
		if x.Op == hclsyntax.OpEqual || x.Op == hclsyntax.OpNotEqual {
			if m.current == nil || m.current.block == nil || m.current.block.Type != "variable" {
				return
			}
			if m.Concrete || m.parent != nil || !m.current.nonNull {
				return
			}
			a, b := m.fact(x.LHS, ctx), m.fact(x.RHS, ctx)
			if a.Safe && b.Safe && (a.NonNull && b.Null || a.Null && b.NonNull) {
				if x.Op == hclsyntax.OpNotEqual {
					m.add("TFCK_NULL_VALIDATION", "warning", "The input contract already rules out null", x.Range())
				} else {
					m.add("TFCK_NULL_CONFLICT", "error", "A non-null input cannot satisfy this null-only validation", x.Range())
				}
			}
			return
		}
		warn(x.LHS)
		if x.Op != hclsyntax.OpLogicalAnd && x.Op != hclsyntax.OpLogicalOr {
			warn(x.RHS)
		}
	}
}
