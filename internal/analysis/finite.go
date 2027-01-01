package analysis

import (
	"maps"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

// maxCombinations bounds the values of several inputs tried together.
const maxCombinations = 64

// settled reports whether a condition has the same answer for every value that
// the validations of its inputs permit, and that answer.
func (m *module) settled(e hcl.Expression) (answer, ok bool) {
	combinations := []bindings{{}}
	finite := false
	for _, tr := range m.syntaxOf(e).variables {
		if tr.RootName() != "var" || len(tr) < 2 {
			continue
		}
		name := traversalName(tr[1])
		if _, seen := combinations[0][name]; seen {
			continue
		}
		values := m.permitted(name)
		finite = finite || len(values) > 0
		if len(values) == 0 {
			values = []cty.Value{cty.DynamicVal}
		}
		if len(combinations)*len(values) > maxCombinations {
			return false, false
		}
		var next []bindings
		for _, chosen := range combinations {
			for _, v := range values {
				with := maps.Clone(chosen)
				with[name] = v
				next = append(next, with)
			}
		}
		combinations = next
	}
	if !finite {
		return false, false // Plain evaluation has decided it if it can.
	}
	for i, chosen := range combinations {
		v, ds := e.Value(m.context(e, bindings{"var": cty.ObjectVal(chosen)}))
		v, _ = v.Unmark()
		v, err := convert.Convert(v, cty.Bool)
		if ds.HasErrors() || err != nil || !v.IsKnown() || v.IsNull() || i > 0 && v.True() != answer {
			return false, false
		}
		answer = v.True()
	}
	return answer, true
}

// permitted lists the values of an input with a small domain that pass its own
// validations. It returns none if the domain is not known to be small.
func (m *module) permitted(name string) []cty.Value {
	d := m.items["var."+name]
	if d == nil || d.block == nil || d.deferred {
		return nil
	}
	m.resolve("var." + name)
	var values, out []cty.Value
	if d.exact == cty.Bool {
		values = []cty.Value{cty.True, cty.False}
		if !d.nonNull {
			values = append(values, cty.NullVal(cty.Bool))
		}
	} else {
		root := hcl.TraverseRoot{Name: "var"}
		for _, choice := range sorted(m.refine(&hclsyntax.ScopeTraversalExpr{Traversal: hcl.Traversal{root, hcl.TraverseAttr{Name: name}}}).choices) {
			values = append(values, cty.StringVal(choice))
		}
	}
	for _, v := range values {
		if m.accepts(d.block, name, v) {
			out = append(out, v)
		}
	}
	return out
}

// accepts reports whether no validation of an input certainly rejects a value.
func (m *module) accepts(b *hcl.Block, name string, value cty.Value) bool {
	for _, v := range m.blocksOf(b.Body, "validation") {
		cond := m.attributesOf(v.Body)["condition"]
		if cond == nil {
			continue
		}
		scope := bindings{name: value}
		for _, tr := range m.syntaxOf(cond.Expr).variables {
			if other := traversalName(tr[min(1, len(tr)-1)]); tr.RootName() == "var" && other != name {
				scope[other] = cty.DynamicVal
			}
		}
		result, ds := cond.Expr.Value(m.context(cond.Expr, bindings{"var": cty.ObjectVal(scope)}))
		result, _ = result.Unmark()
		if result, err := convert.Convert(result, cty.Bool); !ds.HasErrors() && err == nil && result.IsKnown() && (result.IsNull() || result.False()) {
			return false
		}
	}
	return true
}
