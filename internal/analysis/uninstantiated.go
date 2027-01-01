package analysis

import (
	"maps"

	"github.com/hashicorp/hcl/v2"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

// validateBody checks a declaration that has no instances. Terraform still
// validates its body once, before planning, with unknown instance keys. In that
// walk constants and locals built from them have values, while inputs,
// resources and modules are unknown. Using a value that only tfck knows, such
// as an input of a concrete run, would report errors that Terraform does not.
func (m *module) validateBody(key string, b *hcl.Block, meta hcl.Attributes, config hcl.Body, scope bindings) {
	if m.assume != nil {
		return // No finding here depends on an assumed input.
	}
	d := m.current
	validating := m.validating
	budget, trace, virtual, each := m.budget, m.Trace, d.virtual, d.eachType
	defer func() {
		m.validating, m.budget, m.Trace, d.virtual, d.eachType = validating, budget, trace, virtual, each
	}()
	m.validating, m.Trace, d.virtual, d.eachType = true, false, true, cty.NilType
	if b.Type == "action" {
		m.checkAction(b, meta, config, scope)
	} else {
		m.resource(key, b, meta, config, scope, 0)
	}
}

// validateModule does the same for a module call without instances: Terraform
// validates its body once, with unknown inputs.
func (m *module) validateModule(b *hcl.Block, meta hcl.Attributes, scope bindings) {
	if m.assume != nil {
		return
	}
	child := m.child(b, meta, scope)
	if child == nil {
		return
	}
	child.dormant = true
	for _, key := range sorted(child.items) {
		if d := child.items[key]; d.block != nil {
			m.incompleteIgnoreBody(d.block.Body)
		} else if d.expr != nil {
			m.incompleteIgnoreRange(d.expr.Range())
		}
	}
	m.children = append(m.children, child)
}

// validationValue evaluates an expression as the validation walk does.
func (m *module) validationValue(e hcl.Expression, vars bindings) cty.Value {
	scope := maps.Clone(vars)
	if scope == nil {
		scope = bindings{}
	}
	for _, tr := range m.syntaxOf(e).variables {
		key := referenceKey(tr)
		_, bound := vars[tr.RootName()]
		d := m.items[key]
		if bound || d == nil || m.constantLocal(key) {
			continue
		}
		scope[key] = cty.DynamicVal
		if tr.RootName() == "var" {
			m.resolve(key)
			if d.optional != cty.NilType {
				scope[key] = cty.UnknownVal(d.optional.WithoutOptionalAttributesDeep())
			}
		}
	}
	ctx := m.context(e, scope)
	m.checkObjectKeys(e, ctx)
	v, ds := m.value(e, ctx, scope, 0, true)
	if ds.HasErrors() {
		m.evalDiags(e, ctx, v, ds, scope, nil)
		return cty.DynamicVal
	}
	return v
}

// constantLocal reports whether a local depends on nothing but other locals.
func (m *module) constantLocal(key string) bool {
	d := m.items[key]
	if d == nil || d.expr == nil {
		return false
	}
	constant, seen := m.constantLocals[key]
	if seen {
		return constant
	}
	if m.constantLocals == nil {
		m.constantLocals = map[string]bool{}
	}
	m.constantLocals[key] = false // A cycle has no value.
	for _, tr := range m.syntaxOf(d.expr).variables {
		if root := tr.RootName(); root != "path" && root != "terraform" && !m.constantLocal(referenceKey(tr)) {
			return false
		}
	}
	m.constantLocals[key] = true
	return true
}

// validateConditions evaluates conditions without deciding them.
func (m *module) validateConditions(body hcl.Body, name string, vars bindings) {
	for _, b := range m.blocksOf(body, name) {
		if a := m.attributesOf(b.Body)["condition"]; a != nil && len(a.Expr.Variables()) > 0 {
			if _, err := convert.Convert(m.eval(a.Expr, vars), cty.Bool); err != nil {
				m.add("TFCK_CONDITION", "error", "Condition requires a bool", a.Expr.Range())
			}
		}
	}
}
