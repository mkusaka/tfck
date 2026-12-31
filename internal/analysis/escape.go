package analysis

import (
	"slices"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// Peel off language metadata before opening the escape block. Inside it, a
// name such as count or lifecycle belongs to the provider, not Terraform.
func (m *module) configBody(body hcl.Body, schema *hcl.BodySchema) (*hcl.BodyContent, hcl.Body) {
	meta, rest, ds := body.PartialContent(schema)
	m.diags(ds)
	var escape *hcl.Block
	for _, b := range meta.Blocks {
		if b.Type == "_" {
			if escape != nil {
				m.add("TFCK_DUPLICATE", "error", "Duplicate escaping block", b.DefRange, escape.DefRange)
				continue
			}
			escape = b
		}
	}
	if native, ok := body.(*hclsyntax.Body); ok {
		if len(meta.Attributes) == 0 && len(meta.Blocks) == 0 && !ds.HasErrors() {
			return meta, native
		}
		config := &hclsyntax.Body{SrcRange: native.SrcRange, EndRange: native.EndRange, Attributes: hclsyntax.Attributes{}}
		for name, a := range native.Attributes {
			if meta.Attributes[name] == nil {
				config.Attributes[name] = a
			}
		}
		for _, b := range native.Blocks {
			if !slices.ContainsFunc(schema.Blocks, func(h hcl.BlockHeaderSchema) bool { return b.Type == h.Type }) {
				config.Blocks = append(config.Blocks, b)
			}
		}
		if escape != nil {
			unescaped := escape.Body.(*hclsyntax.Body)
			for name, a := range unescaped.Attributes {
				if prev := config.Attributes[name]; prev != nil {
					m.add("TFCK_DUPLICATE", "error", "Duplicate escaped argument", a.NameRange, prev.NameRange)
					continue
				}
				config.Attributes[name] = a
			}
			config.Blocks = append(config.Blocks, unescaped.Blocks...)
		}
		return meta, config
	}
	if escape != nil {
		rest = hcl.MergeBodies([]hcl.Body{rest, escape.Body})
		_, ds := rest.JustAttributes()
		m.diags(ds)
	}
	return meta, rest
}

var moduleOverrideMeta = languageSchema("source version providers count for_each depends_on", "_ lifecycle locals provider")

func escapeSchema(kind string) *hcl.BodySchema {
	switch kind {
	case "resource":
		return resourceMeta
	case "data", "ephemeral":
		return readOnlyMeta
	case "provider":
		return providerMeta
	case "module":
		return moduleOverrideMeta
	}
	return nil
}

func hasEscape(body *hclsyntax.Body) bool {
	return slices.ContainsFunc(body.Blocks, func(b *hclsyntax.Block) bool { return b.Type == "_" })
}

// Normalize both sides into one escape block so escaped and ordinary provider
// arguments override one another without replacing similarly named metadata.
func (m *module) wrapConfig(body *hclsyntax.Body, schema *hcl.BodySchema) *hclsyntax.Body {
	meta, config := m.configBody(body, schema)
	wrapped := &hclsyntax.Body{SrcRange: body.SrcRange, EndRange: body.EndRange, Attributes: hclsyntax.Attributes{}}
	for name := range meta.Attributes {
		wrapped.Attributes[name] = body.Attributes[name]
	}
	for _, b := range body.Blocks {
		if b.Type != "_" && slices.ContainsFunc(schema.Blocks, func(h hcl.BlockHeaderSchema) bool { return b.Type == h.Type }) {
			wrapped.Blocks = append(wrapped.Blocks, b)
		}
	}
	cfg := config.(*hclsyntax.Body)
	if len(cfg.Attributes) != 0 || len(cfg.Blocks) != 0 {
		wrapped.Blocks = append(wrapped.Blocks, &hclsyntax.Block{Type: "_", Body: cfg, TypeRange: body.MissingItemRange()})
	}
	return wrapped
}
