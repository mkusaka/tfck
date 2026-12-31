package provider

import "github.com/zclconf/go-cty/cty"

// EphemeralDiagnostics checks Terraform's lifetime constraint, independently
// of type and provider validation. No schema means no write-only information.
func (r *Registry) EphemeralDiagnostics(resource string, attrs map[string]cty.Value, blocks NestedBlocks) []Diagnostic {
	var ds diagnostics
	if b := r.schema(resource); b != nil {
		b.checkEphemeral("", attrs, blocks, &ds)
	}
	return ds
}

func (b *block) checkEphemeral(prefix string, attrs map[string]cty.Value, blocks NestedBlocks, ds *diagnostics) {
	for name, v := range attrs {
		f, ok := b.fields[name]
		if _, isBlock := blocks[name]; !ok || isBlock || f.writeOnly || v == cty.NilVal || !v.HasMarkDeep("ephemeral") {
			continue
		}
		if !f.allEphemeralWriteOnly(v) {
			ds.fail("TFCK_EPHEMERAL", fieldPath(prefix, name), "Ephemeral values require a write-only resource argument.", Details{})
		}
	}
	// Walk individual blocks, including representatives whose marks cannot
	// be seen in the unknown value for the group.
	for name, group := range blocks {
		f, ok := b.fields[name]
		if !ok || f.writeOnly {
			continue
		}
		f = f.blockForm()
		if f.nested == nil {
			continue
		}
		for _, item := range group.Instances {
			start := len(*ds)
			f.nested.checkEphemeral(fieldPath(prefix, name)+".", blockAttributes(item.Value), item.Children, ds)
			for i := start; i < len(*ds); i++ {
				d := &(*ds)[i]
				if d.Source == 0 {
					d.Source = item.Source
				}
				d.Possible = d.Possible || item.Sample
			}
		}
	}
}

func (f field) allEphemeralWriteOnly(v cty.Value) bool {
	if f.nested == nil || v.HasMark("ephemeral") {
		return false
	}
	_, marks := v.UnmarkDeepWithPaths()
	for _, p := range marks {
		if _, ephemeral := p.Marks["ephemeral"]; !ephemeral {
			continue
		}
		current := f
		for _, step := range p.Path {
			if attr, ok := step.(cty.GetAttrStep); ok {
				if current.nested == nil {
					break
				}
				current = current.nested.fields[attr.Name]
				if current.writeOnly {
					break
				}
			}
		}
		if !current.writeOnly {
			return false
		}
	}
	return true
}
