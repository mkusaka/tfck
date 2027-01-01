package analysis

import (
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

var checkDataSchema = hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{{Type: "data", LabelNames: []string{"type", "name"}}}}

func (m *module) checkScopedBlocks() {
	for _, b := range m.providerConfigs {
		m.checkProviderConfig(b)
	}
	for _, b := range m.stateBlocks {
		switch b.Type {
		case "removed":
			m.checkRemoved(b)
		case "import":
			m.checkImport(b)
		}
	}
	for _, b := range m.checks {
		body, _, ds := b.Body.PartialContent(&checkDataSchema)
		m.diags(ds)
		scope := bindings{}
		if body != nil {
			for i, data := range body.Blocks {
				if i > 0 {
					m.addDetails(provider.Details{Expected: "at most one data source per check"}, "TFCK_CHECK_DATA", "error", "Multiple data sources in check", data.DefRange, body.Blocks[0].DefRange)
					break
				}
				key := "data." + strings.Join(data.Labels, ".")
				prev, address := m.current, m.address
				checkKey := "check." + b.Labels[0] + "." + key
				m.current, m.address = &decl{block: data, deps: map[string]bool{}}, m.prefix+checkKey
				meta, config := m.resourceMetadata(data)
				attrs := meta.Attributes
				for _, name := range []string{"count", "for_each"} {
					if a := attrs[name]; a != nil {
						m.addDetails(provider.Details{Expected: "a single data source instance"}, "TFCK_CHECK_DATA", "error", "Check data source cannot use "+name, a.NameRange)
					}
				}
				for _, l := range m.blocksOf(data.Body, "lifecycle") {
					m.addDetails(provider.Details{Expected: "data source without a lifecycle block"}, "TFCK_CHECK_DATA", "error", "Check data source cannot use lifecycle", l.DefRange)
				}
				m.dependsOn(attrs)
				scope[key] = m.resource(checkKey, data, attrs, config, nil, 0)
				m.current, m.address = prev, address
			}
		}
		m.conditions(b.Body, "assert", scope)
	}
}

func (m *module) checkProviderConfig(b *hcl.Block) {
	local := b.Labels[0]
	address := m.localProviderAddress(local)
	meta, config := m.configBody(b.Body, providerMeta)
	attrs := attributes(config)
	ref := local
	if alias := meta.Attributes["alias"]; alias != nil {
		v, ds := alias.Expr.Value(nil)
		if text, err := convert.Convert(v, cty.String); err == nil {
			v = text // Terraform accepts alias = true.
		}
		if ds.HasErrors() || v.IsNull() || !v.IsKnown() || v.Type() != cty.String || !identifier(v.AsString()) {
			m.addDetails(provider.Details{Expected: "constant provider alias identifier"}, "TFCK_PROVIDER", "error", "Invalid provider configuration alias", alias.Expr.Range())
			return
		}
		ref += "." + v.AsString()
	}
	prev := m.address
	m.address = m.prefix + "provider." + ref
	defer func() { m.address = prev }()
	key := provider.ConfigurationKey(address)
	// Terraform validate skips an empty configuration, including alias-only
	// blocks. The provider can obtain defaults when it is configured later.
	if _, ds := config.Content(&hcl.BodySchema{}); !ds.HasErrors() {
		return
	}
	t := m.Provider.Type(key)
	// shortcut: nested provider configs use native HCL, until schema-driven JSON block decoding is available.
	if strings.HasSuffix(b.DefRange.Filename, ".tf.json") {
		for name := range attrs {
			if name == "dynamic" || m.Provider.ConfigurationBlock(key, name) {
				m.add("TFCK_SCOPE", "deferred", "Nested provider configuration validation requires native HCL syntax", b.DefRange)
				return
			}
		}
	}
	vals := bindings{}
	for _, name := range sorted(attrs) {
		a := attrs[name]
		vals[name] = m.eval(a.Expr, nil)
		m.checkResourceCoercion(t, name, a.Expr, vals[name])
	}
	if !t.IsObjectType() {
		message := "Provider configuration schema unavailable"
		if address != "" {
			message += " for " + address
		}
		m.add("TFCK_SCOPE", "deferred", message, b.DefRange)
		return
	}
	var sources []providerSource
	nested := m.nested(config, nil, vals, &sources, 1, key)
	m.addProviderDiagnostics(key, providerSource{header: b.DefRange, body: config, attrs: attrs}, true, sources, m.Provider.ValidateBlocks(m.ctx, key, vals, nested))
}
