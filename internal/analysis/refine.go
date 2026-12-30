package analysis

import (
	"fmt"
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
	choices          map[string]hcl.Range
	choicesAt        hcl.Range
}

func (m *module) checkValidation(resource string, attrs hcl.Attributes, vals bindings, nested provider.NestedBlocks, baseline []provider.Diagnostic) {
	if m.Concrete || m.parent != nil || m.ctx.Err() != nil {
		return
	}
	live := m.Provider.HasRPC(resource)
	for _, k := range sorted(vals) {
		a := attrs[k]
		rules := m.Provider.Constraints(resource, k)
		if a == nil || !live && len(rules) == 0 {
			continue
		}
		domain := m.refine(a.Expr)
		var via []hcl.Range
		if domain.path == "" && m.possible > 0 {
			domain, via = m.checkBounds(a.Expr)
		}
		if domain.path != "" && domain.lower <= domain.upper {
			m.compareDomain(domain, rules, resource, k, vals, nested, baseline, live, append(via, a.Expr.Range())...)
		}
	}
}

func (m *module) refine(e hcl.Expression) scalarDomain {
	path := attrPath(e)
	name, ok := strings.CutPrefix(path, "var.")
	if !ok || strings.Contains(name, ".") {
		return scalarDomain{}
	}
	if _, set := m.inputs[name]; set {
		return scalarDomain{}
	}
	d := m.items[path]
	if d == nil || d.block == nil || !d.done || d.invalid || d.val.IsKnown() || d.val.ContainsMarked() {
		return scalarDomain{}
	}
	typ := d.val.Type()
	if typ != cty.Number && typ != cty.String {
		return scalarDomain{}
	}
	validations := blocks(d.block.Body, "validation")
	if len(validations) == 0 {
		return scalarDomain{}
	}
	domain := newDomain(path)
	for _, b := range validations {
		cond := attributes(b.Body)["condition"]
		if cond == nil || !domain.intersect(cond.Expr, typ) {
			return scalarDomain{}
		}
	}
	return domain
}

func newDomain(path string) scalarDomain {
	return scalarDomain{path: path, lower: math.MinInt64, upper: math.MaxInt64}
}

type validationWitness struct {
	value cty.Value
	at    hcl.Range
}

type probeKey struct {
	resource, attribute, value string
	at                         hcl.Range
}

func (d scalarDomain) catalogMismatch(rules []provider.Constraint) validationWitness {
	for _, rule := range rules {
		switch rule.Kind {
		case "integer_range":
			if d.upperAt.Filename != "" && d.upper > rule.Max {
				return validationWitness{cty.NumberIntVal(d.upper), d.upperAt}
			}
			if d.lowerAt.Filename != "" && d.lower < rule.Min {
				return validationWitness{cty.NumberIntVal(d.lower), d.lowerAt}
			}
		case "enum":
			for _, choice := range sorted(d.choices) {
				if !slices.Contains(rule.Values, choice) {
					return validationWitness{cty.StringVal(choice), d.choicesAt}
				}
			}
		}
	}
	return validationWitness{}
}

func (d scalarDomain) witnesses() []validationWitness {
	var out []validationWitness
	if d.lowerAt.Filename != "" && (d.lower != d.upper || d.upperAt.Filename == "") {
		out = append(out, validationWitness{cty.NumberIntVal(d.lower), d.lowerAt})
	}
	if d.upperAt.Filename != "" {
		out = append(out, validationWitness{cty.NumberIntVal(d.upper), d.upperAt})
	}
	// shortcut: sample the first 16 choices in lexical order to bound RPC cost; revisit if large enums need full coverage.
	choices := sorted(d.choices)
	for _, choice := range choices[:min(len(choices), 16)] {
		out = append(out, validationWitness{cty.StringVal(choice), d.choices[choice]})
	}
	return out
}

func (m *module) compareDomain(domain scalarDomain, rules []provider.Constraint, resource, attribute string, vals bindings, nested provider.NestedBlocks, baseline []provider.Diagnostic, live bool, related ...hcl.Range) {
	code, catalogMsg := "TFCK_RANGE", "Variable validation permits an integer outside the provider range"
	if domain.choices != nil {
		code, catalogMsg = "TFCK_ENUM", "Variable validation permits a value outside the provider enumeration"
	}
	catalog := domain.catalogMismatch(rules)
	m.possible++
	defer func() { m.possible-- }()
	if live {
		for _, w := range domain.witnesses() {
			if m.ctx.Err() != nil {
				return
			}
			actual := provider.Display(w.value)
			key := probeKey{resource, attribute, actual, w.at}
			if w.value.Type() == cty.String {
				key.value = w.value.AsString()
			}
			if m.probed[key] {
				continue
			}
			if m.probed == nil {
				m.probed = map[probeKey]bool{}
			}
			m.probed[key] = true
			if !m.Provider.Probe(m.ctx, resource, attribute, vals, nested, baseline, w.value) {
				continue
			}
			details := provider.Details{Actual: actual, Expected: catalogExpectation(rules, code)}
			message := "Provider rejects a value permitted by variable validation"
			if catalog.at.Filename != "" && w.value.RawEquals(catalog.value) {
				message = catalogMsg
				catalog = validationWitness{}
			}
			m.addDetails(details, code, "warning", message, w.at, related...)
		}
	}
	if catalog.at.Filename != "" {
		m.add(code, "warning", catalogMsg, catalog.at, related...)
	}
}

func catalogExpectation(rules []provider.Constraint, code string) string {
	for _, rule := range rules {
		if code == "TFCK_RANGE" && rule.Kind == "integer_range" {
			return fmt.Sprintf("integer in [%d, %d]", rule.Min, rule.Max)
		}
		if code == "TFCK_ENUM" && rule.Kind == "enum" {
			values := make([]string, 0, len(rule.Values))
			for _, v := range rule.Values {
				values = append(values, provider.Display(cty.StringVal(v)))
			}
			return "one of " + strings.Join(values, ", ")
		}
	}
	return ""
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
	allowed := map[string]hcl.Range{}
	if !enumChoices(expr, d.path, allowed) {
		return false
	}
	if d.choices == nil {
		d.choices = allowed
		d.choicesAt = expr.Range()
	} else {
		for candidate := range d.choices {
			if _, ok := allowed[candidate]; !ok {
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

func enumChoices(e hcl.Expression, path string, out map[string]hcl.Range) bool {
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
		out[v.AsString()] = expr.Range()
	}
	return true
}
