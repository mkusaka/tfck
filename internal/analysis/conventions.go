package analysis

import (
	"maps"
	"path/filepath"
	"strings"

	"github.com/agext/levenshtein"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	tfaddr "github.com/hashicorp/terraform-registry-address"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

// missingType reports a type that the selected provider does not have.
func (m *module) missingType(b *hcl.Block, resource string) bool {
	details, missing := m.Provider.MissingType(resource)
	if missing {
		details.Actual = b.Labels[0]
		m.addDetails(details, "TFCK-V013", "error", "The provider has no such "+map[string]string{"resource": "resource type", "data": "data source", "ephemeral": "ephemeral resource type", "action": "action type"}[b.Type], b.LabelRanges[0])
	}
	return missing || m.misspelledProvider(b)
}

// misspelledProvider handles a type such as aaws_instance, whose prefix names
// a provider that nothing else mentions. Terraform would look for it in the
// registry. The type has to exist in a provider with a name one letter away.
func (m *module) misspelledProvider(b *hcl.Block) bool {
	name := b.Labels[0]
	local, rest, ok := strings.Cut(name, "_")
	if !ok || m.attributesOf(b.Body)["provider"] != nil {
		return false
	}
	prefix := ""
	if b.Type != "resource" {
		prefix = b.Type + "."
	}
	known := map[string]string{}
	for _, config := range m.providerConfigs {
		known[config.Labels[0]] = m.localProviderAddress(config.Labels[0])
	}
	maps.Copy(known, m.requiredProviders)
	if known[local] != "" {
		return false
	}
	for _, other := range sorted(known) {
		right := other + "_" + rest
		if levenshtein.Distance(local, other, nil) == 1 && m.Provider.Type(provider.ResourceKey(known[other], prefix+right)).IsObjectType() {
			m.addDetails(provider.Details{Actual: name, Suggestion: right}, "TFCK-V013", "error", "There is no provider "+local+" here, and "+other+" has this type", b.LabelRanges[0])
			return true
		}
	}
	return false
}

// checkConventions reports valid configuration that makes a plan harder to
// reproduce or to analyze. Only the check for types runs by default: without
// them, neither Terraform nor tfck can reject a wrong value early.
func (m *module) checkConventions() {
	enabled := func(code string) bool { level := m.Rules[code]; return level != "" && level != "off" }
	if m.Rules["TFCK_UNTYPED"] != "off" {
		for _, key := range sorted(m.items) {
			if d := m.items[key]; strings.HasPrefix(key, "var.") && d.block != nil && attributes(d.block.Body)["type"] == nil {
				m.add("TFCK_UNTYPED", "warning", key+" has no type, so tfck and Terraform accept any value", d.pos)
			}
		}
	}
	if enabled("TFCK_UNPINNED") {
		m.checkUnpinned()
	}
	if enabled("TFCK_LEGACY") {
		m.checkLegacySyntax()
	}
}

func (m *module) checkUnpinned() {
	for _, key := range sorted(m.items) {
		d := m.items[key]
		if d.block == nil || !strings.HasPrefix(key, "module.") {
			continue
		}
		attrs := m.attributesOf(d.block.Body)
		a := attrs["source"]
		if a == nil {
			continue
		}
		v, ds := a.Expr.Value(nil)
		if ds.HasErrors() || v.Type() != cty.String || !v.IsKnown() || v.IsNull() {
			continue
		}
		source := v.AsString()
		if _, err := tfaddr.ParseModuleSource(source); err == nil {
			if attrs["version"] == nil {
				m.add("TFCK_UNPINNED", "warning", "This registry module has no version, so init installs the latest one", a.Expr.Range())
			}
		} else if gitSource(source) && !strings.Contains(source, "?ref=") && !strings.Contains(source, "&ref=") {
			m.add("TFCK_UNPINNED", "warning", "This Git source has no ref, so init installs the default branch", a.Expr.Range())
		}
	}
	reported := map[string]bool{}
	for _, key := range sorted(m.items) {
		d := m.items[key]
		if d.block == nil || d.block.Type != "resource" && d.block.Type != "data" && d.block.Type != "ephemeral" {
			continue
		}
		address := m.resourceProvider(d.block.Labels[0], attributes(d.block.Body)["provider"])
		if address == "" || strings.HasPrefix(address, "terraform.io/") || len(m.providerVersions[address]) > 0 || reported[address] {
			continue
		}
		reported[address] = true
		m.addDetails(provider.Details{Expected: "a version in required_providers"}, "TFCK_UNPINNED", "warning", "No version constraint for provider "+strings.TrimPrefix(address, "registry.terraform.io/"), d.pos)
	}
}

func gitSource(source string) bool {
	return strings.HasPrefix(source, "git::") || strings.HasPrefix(source, "git@") || strings.HasPrefix(source, "github.com/") || strings.HasPrefix(source, "bitbucket.org/")
}

// checkLegacySyntax reports forms that Terraform keeps for old configurations.
func (m *module) checkLegacySyntax() {
	for _, name := range sorted(m.sources) {
		if filepath.Dir(filepath.FromSlash(name)) != "." || !configName(name) || strings.HasSuffix(name, ".json") {
			continue
		}
		f := m.parse(name, m.sources[name]).file
		if f == nil {
			continue
		}
		report := func(message, suggestion string, r hcl.Range) {
			m.addDetails(provider.Details{Suggestion: suggestion}, "TFCK_LEGACY", "warning", message, r)
		}
		index := func(tr hcl.Traversal) {
			for _, step := range tr {
				if x, ok := step.(hcl.TraverseIndex); ok && x.SrcRange.CanSliceBytes(m.sources[name]) && strings.HasPrefix(string(x.SrcRange.SliceBytes(m.sources[name])), ".") {
					report("Legacy index syntax", "["+strings.TrimPrefix(string(x.SrcRange.SliceBytes(m.sources[name])), ".")+"]", x.SrcRange)
				}
			}
		}
		_ = hclsyntax.VisitAll(f.Body.(*hclsyntax.Body), func(n hclsyntax.Node) hcl.Diagnostics {
			switch x := n.(type) {
			case *hclsyntax.ScopeTraversalExpr:
				index(x.Traversal)
			case *hclsyntax.RelativeTraversalExpr:
				index(x.Traversal)
			case *hclsyntax.TemplateWrapExpr:
				report("This template contains only an expression", string(x.Wrapped.Range().SliceBytes(m.sources[name])), x.Range())
			case *hclsyntax.FunctionCallExpr:
				if strings.TrimPrefix(x.Name, "core::") == "lookup" && len(x.Args) == 2 && !x.ExpandFinal {
					report("lookup without a default is deprecated; use an index", "", x.Range())
				}
			}
			return nil
		})
	}
}
