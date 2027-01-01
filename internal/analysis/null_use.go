package analysis

import (
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// Check only evaluated operands. Conditional branches, short-circuit RHSs
// and lazy arguments need path facts, so do not descend into them blindly.
func (m *module) checkNullUse(e hcl.Expression, ctx *hcl.EvalContext) {
	warn := func(arg hcl.Expression) {
		arg = unparen(arg)
		if path := attrPath(arg); m.Concrete || !strings.HasPrefix(path, "var.") && (m.Strict || !strings.HasPrefix(path, "local.") && !strings.HasPrefix(path, "each.value.")) {
			return
		}
		f := m.fact(arg, ctx)
		if !f.Safe || f.NonNull || f.Null {
			return
		}
		if !m.Strict {
			m.checkReachingNull(arg)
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
			if len(x.Args) == 2 && strings.HasSuffix(x.Name, "join") {
				warn(x.Args[1])
			}
		}
	case *hclsyntax.ForExpr:
		warn(x.CollExpr)
	case *hclsyntax.RelativeTraversalExpr:
		warn(x.Source)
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

// Meta-arguments determine instance addresses. A null count or collection is
// invalid even when a particular environment usually supplies a value.
func (m *module) checkMetaNull(e hcl.Expression) {
	if !m.Strict || m.Concrete || !strings.HasPrefix(attrPath(e), "var.") {
		return
	}
	f := m.fact(e, nil)
	if f.Safe && !f.NonNull && !f.Null {
		m.possible++
		m.add("TFCK_NULL_META", "warning", "A nullable input may produce an invalid instance count or collection", e.Range())
		m.possible--
	}
}

// Surface a supplied null that is consumed by a nested optional default.
// Inspect only literal assignments. Do not infer caller intent from computed
// resource objects or disclose object keys in diagnostics.
func (m *module) checkOptional(e hcl.Expression, defs *typeexpr.Defaults) {
	if defs == nil || !m.Strict || e == nil {
		return
	}
	pairs, ds := hcl.ExprMap(e)
	if ds.HasErrors() {
		return
	}
	for _, p := range pairs {
		k, ds := p.Key.Value(nil)
		if ds.HasErrors() || k.IsMarked() || k.Type() != cty.String || !k.IsKnown() || k.IsNull() {
			continue
		}
		name := k.AsString()
		if def, ok := defs.DefaultValues[name]; ok && !def.IsNull() {
			if literal, ok := p.Value.(*hclsyntax.LiteralValueExpr); ok && literal.Val.IsNull() {
				m.add("TFCK_OPTIONAL_DEFAULT", "warning", "An explicit null here selects the optional attribute default", p.Value.Range())
			}
		}
		m.checkOptional(p.Value, defs.Children[name])
	}
}
