package crosscheck

import (
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

func metaJSONLimit(d metaFinding, orig metaTree, converted bool) bool {
	b := metaParse(d.at.file, orig[d.at.file])
	if b == nil {
		return false
	}
	var expr hclsyntax.Expression
	var name string
	metaWalk(b, func(a *hclsyntax.Attribute, _ *hclsyntax.Block) {
		if a.NameRange.Start.Byte == d.at.byte {
			expr, name = a.Expr, a.Name
		}
	}, func(*hclsyntax.Block) {})
	if expr == nil {
		return false
	}
	switch d.code {
	case "TFCK_TRY", "TFCK_CAN", "TFCK_LOOKUP", "TFCK_COALESCE", "TFCK_COALESCELIST", "TFCK_CONVERSION", "TFCK_NULL_BRANCH", "TFCK_HIDDEN_ATTRIBUTE":
		// The documented fallback inspection uses native expression nodes, not HCL inside JSON templates.
		return !converted && metaNativeFallback(d.code, expr)
	case "TFCK_DUPLICATE_KEY":
		// Duplicate literal key checking requires native object constructor nodes (architecture: JSON limits).
		return !converted && metaAnyExpr(expr, func(n hclsyntax.Node) bool { _, ok := n.(*hclsyntax.ObjectConsExpr); return ok })
	case "TFCK_NULL_USE":
		// The documented null-operand inspection is native-only; a JSON template's operations are opaque to it.
		return !converted && metaAnyExpr(expr, func(n hclsyntax.Node) bool {
			switch n.(type) {
			case *hclsyntax.BinaryOpExpr, *hclsyntax.UnaryOpExpr, *hclsyntax.FunctionCallExpr, *hclsyntax.ForExpr, *hclsyntax.TemplateExpr, *hclsyntax.ScopeTraversalExpr, *hclsyntax.IndexExpr:
				return true
			}
			return false
		})
	case "TFCK_KEYS":
		// JSON does not refine keys through native comprehensions (architecture: JSON limits).
		return converted && name == "for_each" && d.severity == "deferred" && metaAnyExpr(expr, func(n hclsyntax.Node) bool {
			if _, ok := n.(*hclsyntax.ForExpr); ok {
				return true
			}
			x, ok := n.(*hclsyntax.ScopeTraversalExpr)
			if !ok || x.Traversal.RootName() != "local" || len(x.Traversal) != 2 {
				return false
			}
			ref, ok := x.Traversal[1].(hcl.TraverseAttr)
			if !ok {
				return false
			}
			for _, block := range b.Blocks {
				if a := block.Body.Attributes[ref.Name]; block.Type == "locals" && a != nil {
					if _, ok := a.Expr.(*hclsyntax.ForExpr); ok {
						return true
					}
				}
			}
			return false
		})
	}
	return false
}

func metaAnyExpr(e hclsyntax.Expression, f func(hclsyntax.Node) bool) bool {
	found := false
	_ = hclsyntax.VisitAll(e, func(n hclsyntax.Node) hcl.Diagnostics { found = found || f(n); return nil })
	return found
}

func metaNativeFallback(code string, expr hclsyntax.Expression) bool {
	return metaAnyExpr(expr, func(n hclsyntax.Node) bool {
		if code == "TFCK_NULL_BRANCH" {
			_, ok := n.(*hclsyntax.ConditionalExpr)
			return ok
		}
		call, ok := n.(*hclsyntax.FunctionCallExpr)
		if !ok {
			return false
		}
		switch code {
		case "TFCK_HIDDEN_ATTRIBUTE":
			return call.Name == "try" || call.Name == "can" || call.Name == "lookup"
		case "TFCK_CONVERSION":
			return strings.HasPrefix(call.Name, "to")
		}
		return strings.EqualFold(code, "TFCK_"+call.Name)
	})
}
