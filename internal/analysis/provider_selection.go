package analysis

import (
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

func (m *module) readProviderRequirements(body hcl.Body) {
	for _, b := range blocks(body, "required_providers") {
		for local, a := range attributes(b.Body) {
			address := provider.ImpliedSource(local)
			pairs, _ := hcl.ExprMap(a.Expr)
			for _, pair := range pairs {
				key, ds := pair.Key.Value(nil)
				if ds.HasErrors() || !key.RawEquals(cty.StringVal("source")) {
					continue
				}
				address = ""
				v, ds := pair.Value.Value(nil)
				if !ds.HasErrors() && v.IsKnown() && !v.IsNull() && v.Type() == cty.String {
					address = provider.SourceAddress(v.AsString())
				}
			}
			if m.requiredProviders == nil {
				m.requiredProviders = make(map[string]string)
			}
			m.requiredProviders[local] = address
		}
	}
}

func providerRef(expr hcl.Expression) string {
	tr, ds := staticTraversal(expr)
	if ds.HasErrors() {
		return ""
	}
	switch len(tr) {
	case 1:
		return tr.RootName()
	case 2:
		if alias, ok := tr[1].(hcl.TraverseAttr); ok {
			return tr.RootName() + "." + alias.Name
		}
	}
	return ""
}

func (m *module) providerAddress(ref string) string {
	if address, ok := m.providerRemaps[ref]; ok {
		return address
	}
	local, _, _ := strings.Cut(ref, ".")
	return m.localProviderAddress(local)
}

func (m *module) localProviderAddress(local string) string {
	if address, ok := m.requiredProviders[local]; ok {
		return address
	}
	return provider.ImpliedSource(local)
}

func (m *module) remapProviders(attr *hcl.Attribute) map[string]string {
	if attr == nil {
		return nil
	}
	pairs, _ := hcl.ExprMap(attr.Expr)
	remaps := make(map[string]string, len(pairs))
	for _, pair := range pairs {
		if child := providerRef(pair.Key); child != "" {
			remaps[child] = m.providerAddress(providerRef(pair.Value))
		}
	}
	return remaps
}

func (m *module) resourceProvider(typ string, attr *hcl.Attribute) string {
	if attr != nil {
		return m.providerAddress(providerRef(attr.Expr))
	}
	local, _, _ := strings.Cut(typ, "_")
	return m.providerAddress(local)
}

// Inspect declarations without evaluating instances. Only executable names in
// need of binding use this pass; diagnostics come from the normal analysis.
func (m *module) bindPlainProviders() error {
	if !m.Provider.NeedsProviderSources() {
		return nil
	}
	scan := &session{Options: m.Options, rootDir: m.rootDir, ctx: m.ctx, sources: map[string][]byte{}, seen: map[string]bool{}}
	root := *m
	root.session = scan
	addresses := make(map[string]bool)
	remaining := m.budget
	var visit func(*module)
	visit = func(mod *module) {
		for _, address := range mod.requiredProviders {
			addresses[address] = true
		}
		for _, b := range mod.providerConfigs {
			addresses[mod.localProviderAddress(b.Labels[0])] = true
		}
		for _, b := range mod.checks {
			if body, _, _ := b.Body.PartialContent(&checkDataSchema); body != nil {
				for _, data := range body.Blocks {
					addresses[mod.resourceProvider(data.Labels[0], attributes(data.Body)["provider"])] = true
				}
			}
		}
		for _, key := range mod.pending {
			if remaining <= 0 || mod.ctx.Err() != nil {
				return
			}
			b := mod.items[key].block
			if b == nil {
				continue
			}
			switch b.Type {
			case "resource", "data", "ephemeral":
				addresses[mod.resourceProvider(b.Labels[0], attributes(b.Body)["provider"])] = true
			case "module":
				remaining--
				if child := mod.loadChild(b, mod.moduleAttributes(b), nil); child != nil {
					visit(child)
				}
			}
		}
	}
	visit(&root)
	view, err := m.Provider.WithProviderSources(addresses)
	if err != nil {
		return err
	}
	m.Provider = view
	return nil
}
