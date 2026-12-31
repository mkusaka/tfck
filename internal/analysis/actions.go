package analysis

import (
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

func (m *module) checkAction(b *hcl.Block, meta hcl.Attributes, config hcl.Body, scope bindings) {
	key := m.resourceSchema(b, meta)
	if !m.Provider.Type(key).IsObjectType() {
		if config != nil {
			m.checkNestedBody(config, scope)
		}
		if !m.missingType(b, key) {
			m.add("TFCK_SCOPE", "deferred", "Action configuration schema unavailable", b.DefRange)
		}
		return
	}
	vals := bindings{}
	var attrs hcl.Attributes
	var nested provider.NestedBlocks
	var sources []providerSource
	if config != nil {
		if _, native := config.(*hclsyntax.Body); native {
			attrs = attributes(config)
			for _, name := range sorted(attrs) {
				vals[name] = m.eval(attrs[name].Expr, scope)
			}
			nested = m.nested(config, scope, vals, &sources, 1, key)
		} else {
			var complete bool
			attrs, nested, complete = m.jsonActionConfig(config, scope, vals, &sources, key, nil)
			if !complete {
				return
			}
		}
	}
	m.addProviderDiagnostics(key, providerSource{header: b.DefRange, body: config, attrs: attrs, scope: scope}, true, sources, m.Provider.ValidateBlocks(m.ctx, key, vals, nested))
}

func (m *module) jsonActionConfig(body hcl.Body, scope bindings, vals bindings, sources *[]providerSource, key string, path []string) (hcl.Attributes, provider.NestedBlocks, bool) {
	content, rest, ds := body.PartialContent(m.Provider.BlockHeaders(key, path))
	m.diags(ds)
	attrs := attributes(rest)
	if a := attrs["dynamic"]; a != nil {
		// shortcut: defer dynamic JSON blocks until their iterator scopes can be decoded.
		m.add("TFCK_SCOPE", "deferred", "Dynamic action configuration requires native HCL syntax", a.NameRange)
		return nil, nil, false
	}
	for _, name := range sorted(attrs) {
		vals[name] = m.eval(attrs[name].Expr, scope)
	}
	nested := provider.NestedBlocks{}
	for _, b := range content.Blocks {
		child := bindings{}
		a, children, ok := m.jsonActionConfig(b.Body, scope, child, sources, key, append(path, b.Type))
		if !ok {
			return nil, nil, false
		}
		item := provider.BlockInstance{Value: cty.ObjectVal(child), Children: children}
		if len(b.Labels) > 0 {
			item.Label = cty.StringVal(b.Labels[0])
		}
		*sources = append(*sources, providerSource{header: b.DefRange, body: b.Body, attrs: a, scope: scope, depth: len(path) + 1})
		item.Source = len(*sources)
		group := nested[b.Type]
		group.Instances = append(group.Instances, item)
		nested[b.Type] = group
	}
	for name, group := range nested {
		vals[name] = nestedValue(group)
	}
	return attrs, nested, true
}

type triggeredAction struct {
	resource *decl
	action   hcl.Expression
}

// checkActionInstances looks up triggered action instances once every
// declaration has a value. Actions usually refer to the resource that triggers
// them, so resolving them earlier would look like a cycle. Terraform rejects a
// missing instance even if the event does not happen.
func (m *module) checkActionInstances() {
	for _, trigger := range m.actionTriggers {
		d := trigger.resource
		if m.ctx.Err() != nil || !d.done {
			return
		}
		attrs := m.attributesOf(d.block.Body)
		shape, _ := d.val.Unmark()
		var scopes []bindings
		switch {
		case attrs["count"] == nil && attrs["for_each"] == nil:
			scopes = []bindings{{}}
		case shape.IsKnown() && !shape.IsNull() && (shape.Type().IsTupleType() || shape.Type().IsObjectType()):
			for it := shape.ElementIterator(); it.Next(); {
				key, _ := it.Element()
				scopes = append(scopes, bindings{"each": cty.ObjectVal(bindings{"key": key}), "count": cty.ObjectVal(bindings{"index": key})})
			}
		default:
			scopes = []bindings{{"each": cty.ObjectVal(bindings{"key": cty.DynamicVal}), "count": cty.ObjectVal(bindings{"index": cty.DynamicVal})}}
		}
		for _, scope := range scopes {
			m.checkActionInstance(trigger.action, scope, d.virtual)
		}
	}
}

func (m *module) checkActionInstance(e hcl.Expression, scope bindings, virtual bool) {
	tr := m.addressTraversal(e, scope)
	name := ""
	if len(tr) == 3 || len(tr) == 4 {
		name = actionReference(tr[:3])
	}
	if m.items[name] == nil {
		return // Reported with the trigger's syntax.
	}
	key := cty.NilVal
	if len(tr) == 4 {
		index, ok := tr[3].(hcl.TraverseIndex)
		if !ok || index.Key == cty.NilVal || index.Key.IsNull() {
			return
		}
		if key = index.Key; !key.IsKnown() || key.IsMarked() {
			key = cty.DynamicVal
		}
	}
	_, d, uncertain := m.lookupAddress(stateAddress{{name, key}}, false, false)
	if d != nil || uncertain {
		return
	}
	if virtual {
		m.possible++
		defer func() { m.possible-- }()
	}
	details := provider.Details{Expected: "existing instance with matching count or for_each keys"}
	m.addDetails(details, "TFCK_REFERENCE", "error", "Action instance does not exist", e.Range(), m.items[name].pos)
}
