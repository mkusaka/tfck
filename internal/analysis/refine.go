package analysis

import (
	"math"
	"math/big"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

// scalarDomain represents the intersection of every validation for one input.
// Missing endpoints are not grounds for a warning. Only report an explicit,
// reachable integer endpoint or string literal outside the provider contract.
type scalarDomain struct {
	path             string
	lower, upper     int64
	lowerAt, upperAt hcl.Range
	choices          map[string]bool
	choicesAt        hcl.Range
}

func (m *module) refine(resource, k string, e hcl.Expression) {
	if m.Concrete || m.parent != nil || m.Provider == nil {
		return
	}
	rules := m.Provider.Constraints(resource, k)
	if len(rules) == 0 {
		return
	}
	path := attrPath(e)
	name, ok := strings.CutPrefix(path, "var.")
	if !ok || strings.Contains(name, ".") {
		return
	}
	if _, set := m.inputs[name]; set {
		return
	}
	d := m.items[path]
	if d == nil || d.block == nil || !d.done || d.invalid || d.val.IsKnown() {
		return
	}
	typ := d.val.Type()
	if typ != cty.Number && typ != cty.String {
		return
	}
	domain := newDomain(path)
	for _, b := range blocks(d.block.Body, "validation") {
		cond := attributes(b.Body)["condition"]
		if cond == nil || !domain.intersect(cond.Expr, typ) {
			return
		}
	}
	m.compareDomain(domain, rules, e.Range())
}

func newDomain(path string) scalarDomain {
	return scalarDomain{path: path, lower: math.MinInt64, upper: math.MaxInt64}
}

func (m *module) compareDomain(domain scalarDomain, rules []provider.Constraint, related ...hcl.Range) {
	if domain.lower > domain.upper {
		return
	}
	m.possible++
	defer func() { m.possible-- }()
	for _, rule := range rules {
		switch rule.Kind {
		case "integer_range":
			at := hcl.Range{}
			if domain.lowerAt.Filename != "" && domain.lower < rule.Min {
				at = domain.lowerAt
			}
			if domain.upperAt.Filename != "" && domain.upper > rule.Max {
				at = domain.upperAt
			}
			if at.Filename != "" {
				m.add("TFCK_RANGE", "warning", "Variable validation permits an integer outside the provider range", at, related...)
				return
			}
		case "enum":
			for choice := range domain.choices {
				if !slices.Contains(rule.Values, choice) {
					m.add("TFCK_ENUM", "warning", "Variable validation permits a value outside the provider enumeration", domain.choicesAt, related...)
					return
				}
			}
		}
	}
}

func (d *scalarDomain) intersect(expr hcl.Expression, t cty.Type) bool {
	switch x := expr.(type) {
	case *hclsyntax.ParenthesesExpr:
		return d.intersect(x.Expression, t)
	case *hclsyntax.BinaryOpExpr:
		if x.Op == hclsyntax.OpLogicalAnd {
			return d.intersect(x.LHS, t) && d.intersect(x.RHS, t)
		}
		if t == cty.Number {
			return d.bound(x)
		}
	}
	if t != cty.String {
		return false
	}
	allowed := map[string]bool{}
	if !enumChoices(expr, d.path, allowed) {
		return false
	}
	if d.choices == nil {
		d.choices = allowed
		d.choicesAt = expr.Range()
	} else {
		for candidate := range d.choices {
			if !allowed[candidate] {
				delete(d.choices, candidate)
			}
		}
	}
	return true
}

func (d *scalarDomain) bound(x *hclsyntax.BinaryOpExpr) bool {
	lhs, rhs := x.LHS, x.RHS
	reversed := attrPath(lhs) != d.path
	if reversed {
		lhs, rhs = rhs, lhs
	}
	if attrPath(lhs) != d.path {
		return false
	}
	// The integer guard is true for every candidate considered here.
	if call, ok := rhs.(*hclsyntax.FunctionCallExpr); ok && x.Op == hclsyntax.OpEqual && call.Name == "floor" && len(call.Args) == 1 && !call.ExpandFinal && attrPath(call.Args[0]) == d.path {
		return true
	}
	switch expr := rhs.(type) {
	case *hclsyntax.LiteralValueExpr:
	case *hclsyntax.UnaryOpExpr:
		if _, ok := expr.Val.(*hclsyntax.LiteralValueExpr); !ok || expr.Op != hclsyntax.OpNegate {
			return false
		}
	default:
		return false
	}
	v, ds := rhs.Value(nil)
	if ds.HasErrors() || v.Type() != cty.Number || v.IsNull() || !v.IsKnown() {
		return false
	}
	n, accuracy := v.AsBigFloat().Int64()
	if accuracy != big.Exact {
		return false
	}
	less := x.Op == hclsyntax.OpLessThan || x.Op == hclsyntax.OpLessThanOrEqual
	more := x.Op == hclsyntax.OpGreaterThan || x.Op == hclsyntax.OpGreaterThanOrEqual
	equal := x.Op == hclsyntax.OpEqual
	if !less && !more && !equal {
		return false
	}
	if reversed {
		less, more = more, less
	}
	strict := x.Op == hclsyntax.OpLessThan || x.Op == hclsyntax.OpGreaterThan
	if strict && less {
		if n == math.MinInt64 {
			return false
		}
		n--
	}
	if strict && more {
		if n == math.MaxInt64 {
			return false
		}
		n++
	}
	if (more || equal) && n >= d.lower {
		d.lower, d.lowerAt = n, x.Range()
	}
	if (less || equal) && n <= d.upper {
		d.upper, d.upperAt = n, x.Range()
	}
	return true
}

func enumChoices(e hcl.Expression, path string, out map[string]bool) bool {
	var values []hcl.Expression
	switch x := e.(type) {
	case *hclsyntax.ParenthesesExpr:
		return enumChoices(x.Expression, path, out)
	case *hclsyntax.BinaryOpExpr:
		if x.Op == hclsyntax.OpLogicalOr {
			return enumChoices(x.LHS, path, out) && enumChoices(x.RHS, path, out)
		}
		if x.Op != hclsyntax.OpEqual {
			return false
		}
		switch path {
		case attrPath(x.LHS):
			values = []hcl.Expression{x.RHS}
		case attrPath(x.RHS):
			values = []hcl.Expression{x.LHS}
		default:
			return false
		}
	case *hclsyntax.FunctionCallExpr:
		if x.Name != "contains" || x.ExpandFinal || len(x.Args) != 2 || attrPath(x.Args[1]) != path {
			return false
		}
		list, ds := hcl.ExprList(x.Args[0])
		if ds.HasErrors() {
			return false
		}
		values = list
	default:
		return false
	}
	for _, expr := range values {
		literal, ok := expr.(*hclsyntax.TemplateExpr)
		if !ok || !literal.IsStringLiteral() {
			return false
		}
		v, ds := literal.Value(nil)
		if ds.HasErrors() || v.Type() != cty.String || !v.IsKnown() || v.IsNull() {
			return false
		}
		out[v.AsString()] = true
	}
	return true
}
