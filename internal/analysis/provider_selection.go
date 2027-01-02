package analysis

import (
	"slices"
	"strings"
	"sync"

	version "github.com/hashicorp/go-version"
	"github.com/hashicorp/hcl/v2"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

func (m *module) readProviderRequirements(body hcl.Body) {
	for _, b := range m.blocksOf(body, "required_providers") {
		for local, a := range attributes(b.Body) {
			address := provider.ImpliedSource(local)
			pairs, _ := hcl.ExprMap(a.Expr)
			requirement := a.Expr // The legacy form is a bare constraint string.
			if len(pairs) > 0 {
				requirement = nil
			}
			for _, pair := range pairs {
				key, ds := pair.Key.Value(nil)
				if !ds.HasErrors() && key.RawEquals(cty.StringVal("version")) {
					requirement = pair.Value
				}
				if !ds.HasErrors() && key.RawEquals(cty.StringVal("configuration_aliases")) {
					aliases, _ := hcl.ExprList(pair.Value)
					for _, alias := range aliases {
						if ref := providerRef(alias); ref != "" {
							m.expectedAliases = append(m.expectedAliases, ref)
						}
					}
				}
				if ds.HasErrors() || !key.RawEquals(cty.StringVal("source")) {
					continue
				}
				address = ""
				v := m.requirementValue(pair.Value)
				if v != cty.NilVal && v.IsKnown() && !v.IsNull() && v.Type() == cty.String {
					address = provider.SourceAddress(v.AsString())
				}
			}
			if m.requiredProviders == nil {
				m.requiredProviders = make(map[string]string)
			}
			m.requiredProviders[local] = address
			if requirement == nil || address == "" {
				continue
			}
			v, _ := requirement.Value(nil)
			if v.Type() != cty.String || !v.IsKnown() || v.IsNull() {
				continue
			}
			if constraints, err := version.NewConstraint(v.AsString()); err == nil {
				if m.providerVersions == nil {
					m.providerVersions = map[string][]versionRequirement{}
				}
				m.providerVersions[address] = append(m.providerVersions[address], versionRequirement{v.AsString(), constraints, requirement.Range()})
			}
		}
	}
}

// A const input can still be supplied at init. Do not use its default to
// choose a provider or quote the resulting address in diagnostics.
func (m *module) requirementValue(expr hcl.Expression) cty.Value {
	refs := expr.Variables()
	if len(refs) == 0 {
		// A context enables JSON string templates, but leaves functions disabled.
		if v, ds := expr.Value(&hcl.EvalContext{}); !ds.HasErrors() {
			return v
		}
		return cty.DynamicVal
	}
	for _, ref := range refs {
		key := referenceKey(ref)
		d := m.items[key]
		if d != nil && d.expr != nil && ref.RootName() == "local" {
			// Terraform 1.17 also accepts locals that are known at init.
			if d.active {
				return cty.NilVal
			}
			d.active = true
			v := m.requirementValue(d.expr)
			d.active = false
			if v == cty.NilVal || attrPath(expr) == key {
				return v
			}
			continue
		}
		if ref.RootName() != "var" || key == "" {
			return cty.NilVal
		}
		if d == nil || d.block == nil {
			return cty.NilVal
		}
		if !d.deferred && attributes(d.block.Body)["const"] == nil {
			return cty.NilVal
		}
	}
	return cty.DynamicVal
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
	if m.unknownRequirements {
		return ""
	}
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
	return m.providerAddress(strings.ToLower(local))
}

// usedProviders names the providers that a module requires or implies.
func (m *module) usedProviders(use func(address string)) {
	for _, address := range m.requiredProviders {
		use(address)
	}
	for _, b := range m.providerConfigs {
		use(m.localProviderAddress(b.Labels[0]))
	}
	for _, b := range m.checks {
		if body, _, _ := b.Body.PartialContent(&checkDataSchema); body != nil {
			for _, data := range body.Blocks {
				use(m.resourceProvider(data.Labels[0], attributes(data.Body)["provider"]))
			}
		}
	}
	for _, key := range m.pending {
		d := m.items[key]
		if d.block == nil || d.deferred {
			continue
		}
		switch d.block.Type {
		case "resource", "data", "ephemeral", "action":
			use(m.resourceProvider(d.block.Labels[0], attributes(d.block.Body)["provider"]))
		}
	}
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
		mod.usedProviders(func(address string) { addresses[address] = true })
		for _, key := range mod.pending {
			if remaining <= 0 || mod.ctx.Err() != nil {
				return
			}
			d := mod.items[key]
			if d.block == nil || d.deferred || d.block.Type != "module" {
				continue
			}
			remaining--
			if child := mod.loadChild(d.block, mod.moduleAttributes(d.block), nil); child != nil {
				visit(child)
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

// assumeProviderVersions permits cached schemas without a lockfile if every
// module accepts their version. The modules are read only if that matters.
func (m *module) assumeProviderVersions() {
	required := sync.OnceValue(func() map[string][]versionRequirement {
		scan := &session{Options: m.Options, rootDir: m.rootDir, ctx: m.ctx, sources: map[string][]byte{}, seen: map[string]bool{}}
		root := scan.newModule(nil, ".", "", map[string]input{})
		out := map[string][]versionRequirement{}
		if root.read() != nil {
			return out
		}
		remaining := 1000
		var visit func(*module)
		visit = func(mod *module) {
			for address, reqs := range mod.providerVersions {
				out[address] = append(out[address], reqs...)
			}
			for _, key := range sorted(mod.items) {
				if b := mod.items[key].block; b != nil && b.Type == "module" && remaining > 0 && m.ctx.Err() == nil {
					remaining--
					if child := mod.loadChild(b, mod.moduleAttributes(b), nil); child != nil {
						visit(child)
					}
				}
			}
		}
		visit(root)
		return out
	})
	m.Provider.AssumeVersions(func(address, text string) bool {
		v, err := version.NewVersion(text)
		return err == nil && !slices.ContainsFunc(required()[address], func(r versionRequirement) bool { return !r.constraints.Check(v) })
	})
}

// softenAssumed turns errors that rest on an assumed schema into warnings:
// another version of the provider can have the argument. Every error that a
// second analysis finds without these schemas holds for all versions.
func (s *session) softenAssumed() {
	assumed := s.Provider.AssumedVersions()
	if len(assumed) == 0 || s.report.Errors == 0 {
		return
	}
	type finding struct {
		code, message string
		at            Location
	}
	certain := map[finding]bool{}
	opt := s.Options
	opt.Provider, opt.settled, opt.Rules = s.Provider.WithoutAssumed(), true, nil
	if report, err := Analyze(s.ctx, opt); err == nil {
		for _, d := range report.Diagnostics {
			if d.Severity == "error" {
				certain[finding{d.Code, d.Message, d.Range}] = true
			}
		}
	}
	var names []string
	for _, address := range sorted(assumed) {
		names = append(names, address[strings.LastIndexByte(address, '/')+1:]+" "+assumed[address])
	}
	for i := range s.report.Diagnostics {
		d := &s.report.Diagnostics[i]
		if d.Severity == "error" && !certain[finding{d.Code, d.Message, d.Range}] {
			d.Severity, d.Certainty = "warning", "possible"
			d.Message = strings.TrimSuffix(d.Message, ".") + ", going by " + strings.Join(names, " and ") + " (no lockfile selects a version)"
			s.report.Errors--
		}
	}
}
