package analysis

import (
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

// checkProviderAliases finds references to provider configurations that do not
// exist. A reference without an alias always resolves, because Terraform
// implies an empty default configuration.
func (m *module) checkProviderAliases() {
	declared := slices.Clone(m.expectedAliases)
	for _, b := range m.providerConfigs {
		if ref := configurationRef(b); ref != "" {
			declared = append(declared, ref)
		} else {
			return // The alias itself is invalid and already reported.
		}
	}
	for ref := range m.providerRemaps {
		declared = append(declared, ref)
	}
	missing := func(e hcl.Expression) {
		ref := providerRef(e)
		if !strings.Contains(ref, ".") || slices.Contains(declared, ref) {
			return
		}
		details := provider.Details{Expected: strings.Join(slices.Compact(slices.Sorted(slices.Values(declared))), ", ")}
		m.addDetails(details, "TFCK_PROVIDER", "error", "No provider configuration "+ref+" in this module", e.Range())
	}
	prev := m.address
	defer func() { m.address = prev }()
	for _, key := range sorted(m.items) {
		b := m.items[key].block
		if b == nil {
			continue
		}
		m.address = m.prefix + key
		switch b.Type {
		case "resource", "data", "ephemeral", "action":
			if a := m.attributesOf(b.Body)["provider"]; a != nil {
				missing(a.Expr)
			}
		case "module":
			m.checkPassedProviders(b, missing)
		}
	}
}

// checkPassedProviders compares the providers of a call with the aliases that
// the called module declares in configuration_aliases.
func (m *module) checkPassedProviders(b *hcl.Block, missing func(hcl.Expression)) {
	var passed []string
	if a := m.attributesOf(b.Body)["providers"]; a != nil {
		pairs, ds := hcl.ExprMap(a.Expr)
		if ds.HasErrors() {
			return
		}
		for _, pair := range pairs {
			passed = append(passed, providerRef(pair.Key))
			missing(pair.Value)
		}
	}
	call := m.calls[b.Labels[0]]
	if call == nil || len(call.instances) == 0 {
		return
	}
	for _, ref := range call.instances[0].expectedAliases {
		if !slices.Contains(passed, ref) {
			m.addDetails(provider.Details{Expected: "providers = { " + ref + " = ... }"}, "TFCK_PROVIDER", "error",
				"The module requires a provider configuration "+ref, b.DefRange)
		}
	}
}

func configurationRef(b *hcl.Block) string {
	a := attributes(b.Body)["alias"]
	if a == nil {
		return b.Labels[0]
	}
	v, ds := a.Expr.Value(nil)
	if ds.HasErrors() || v.Type() == cty.Number {
		return "" // No name starts with a digit.
	}
	v, err := convert.Convert(v, cty.String)
	if err != nil || !v.IsKnown() || v.IsNull() || !identifier(v.AsString()) {
		return ""
	}
	return b.Labels[0] + "." + v.AsString()
}
