package analysis

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// IsOverrideFile identifies the configuration files Terraform loads after the base files.
func IsOverrideFile(name string) bool {
	name = strings.TrimSuffix(filepath.Base(name), ".json")
	return name == "override.tf" || strings.HasSuffix(name, "_override.tf")
}

type declarationHeader struct {
	kind, labels, alias string
}

func overrideHeader(b *hcl.Block) declarationHeader {
	h := declarationHeader{kind: b.Type, labels: strings.Join(b.Labels, "\x00")}
	if b.Type == "provider" {
		if a := attributes(b.Body)["alias"]; a != nil {
			if v, ds := a.Expr.Value(nil); !ds.HasErrors() && v.IsKnown() && !v.IsNull() && v.Type() == cty.String {
				h.alias = v.AsString()
			}
		}
	}
	return h
}

func (m *module) applyOverrides(base, overrides hcl.Blocks) (hcl.Blocks, map[string]*hcl.Attribute, map[*hcl.Block]bool) {
	if len(overrides) == 0 {
		return base, nil, nil
	}
	byHeader := map[declarationHeader]int{}
	locals := hcl.Attributes{}
	var settings []int
	for i, b := range base {
		switch b.Type {
		case "terraform":
			settings = append(settings, i)
		case "locals":
			maps.Copy(locals, attributes(b.Body))
		default:
			h := overrideHeader(b)
			if _, exists := byHeader[h]; !exists {
				byHeader[h] = i
			}
		}
	}
	mergedLocals := hcl.Attributes{}
	deferred := map[*hcl.Block]bool{}
	settingCopies := map[string]hcl.Range{}
	checkedBaseSettings := false
	missing := func(r hcl.Range) {
		m.add("TFCK_REQUIRED", "error", "Override requires a matching declaration in a base file", r)
	}
	for _, b := range overrides {
		if m.ctx.Err() != nil {
			break
		}
		switch b.Type {
		case "locals":
			for name, a := range m.languageAttributes(b.Body) {
				if locals[name] == nil {
					missing(a.NameRange)
				} else {
					mergedLocals[name] = a
				}
			}
			continue
		case "terraform":
			if !checkedBaseSettings {
				for _, i := range settings {
					m.checkSettingCopies(base[i].Body, settingCopies, "")
				}
				checkedBaseSettings = true
			}
			m.checkSettingCopies(b.Body, settingCopies, b.DefRange.Filename+":")
			if len(settings) == 0 {
				settings = append(settings, len(base))
				base = append(base, b)
				continue
			}
			at := settings[0]
			if deferred[base[at]] {
				continue
			}
			bodies := make([]hcl.Body, 0, len(settings))
			for _, i := range settings {
				bodies = append(bodies, base[i].Body)
			}
			merged := mergeTerraform(bodies, b.Body)
			if merged == nil {
				m.languageBody(b.Body, languageBodies["terraform"])
			}
			m.setOverride(base, at, b, merged, deferred)
			for _, i := range settings[1:] {
				base[i] = nil
			}
			settings = settings[:1]
			continue
		case "import", "check", "moved":
			m.add("TFCK_BLOCK", "error", "This block cannot appear in an override file", b.TypeRange)
			continue
		case "removed", "ephemeral":
			// Terraform releases do not consistently apply overrides for these blocks.
			m.add("TFCK_SCOPE", "deferred", "Override semantics for this declaration are unavailable", b.DefRange)
			if i, ok := byHeader[overrideHeader(b)]; ok {
				deferred[base[i]] = true
			}
			continue
		}
		h := overrideHeader(b)
		i, ok := byHeader[h]
		if !ok {
			if b.Type == "provider" && h.alias == "" {
				// An unaliased provider has an implied empty configuration.
				byHeader[h] = len(base)
				base = append(base, b)
			} else {
				missing(b.DefRange)
			}
			continue
		}
		if !deferred[base[i]] {
			m.setOverride(base, i, b, m.mergeDeclaration(base[i], b), deferred)
		}
	}
	return base, mergedLocals, deferred
}

func (m *module) setOverride(base hcl.Blocks, i int, override *hcl.Block, body hcl.Body, deferred map[*hcl.Block]bool) {
	if len(m.ignores) > 0 {
		m.incompleteIgnoreBody(base[i].Body)
		m.incompleteIgnoreBody(override.Body)
	}
	if body == nil {
		m.add("TFCK_SCOPE", "deferred", "Cannot merge this override exactly", override.DefRange)
		deferred[base[i]] = true
		return
	}
	merged := *base[i]
	merged.Body = body
	base[i] = &merged
}

func (m *module) mergeDeclaration(base, override *hcl.Block) hcl.Body {
	a, nativeA := base.Body.(*hclsyntax.Body)
	b, nativeB := override.Body.(*hclsyntax.Body)
	if nativeA && nativeB {
		if schema := escapeSchema(base.Type); schema != nil && (hasEscape(a) || hasEscape(b)) {
			a, b = m.wrapConfig(a, schema), m.wrapConfig(b, schema)
		}
		return mergeNative(a, b, base.Type == "resource" || base.Type == "data", true)
	}
	// For a closed schema, JSON tells us exactly which properties are blocks.
	// shortcut: defer open provider bodies until their block schema is available here.
	schema := languageBodies[base.Type]
	if base.Type == "module" {
		// The module's open part contains only attributes; its block names are reserved.
		schema = moduleOverrideMeta
	}
	if schema == nil {
		return nil
	}
	optional := *schema
	optional.Attributes = slices.Clone(schema.Attributes)
	for i := range optional.Attributes {
		optional.Attributes[i].Required = false
	}
	content, rest, ds := override.Body.PartialContent(&optional)
	if ds.HasErrors() {
		return nil
	}
	if base.Type == "module" {
		attrs, ds := rest.JustAttributes()
		if ds.HasErrors() || hasModuleEscape(content.Blocks) {
			return nil
		}
		maps.Copy(content.Attributes, attrs)
		baseMeta, _, ds := base.Body.PartialContent(moduleOverrideMeta)
		if ds.HasErrors() || hasModuleEscape(baseMeta.Blocks) {
			return nil
		}
	} else if _, ds := rest.Content(&hcl.BodySchema{}); ds.HasErrors() {
		return nil
	}
	omit := &hcl.BodySchema{}
	for name := range content.Attributes {
		omit.Attributes = append(omit.Attributes, hcl.AttributeSchema{Name: name})
	}
	for _, header := range schema.Blocks {
		if slices.ContainsFunc(content.Blocks, func(b *hcl.Block) bool { return b.Type == header.Type }) {
			omit.Blocks = append(omit.Blocks, header)
		}
	}
	_, remaining, ds := base.Body.PartialContent(omit)
	if ds.HasErrors() {
		return nil
	}
	return hcl.MergeBodies([]hcl.Body{remaining, override.Body})
}

func hasModuleEscape(blocks hcl.Blocks) bool {
	return slices.ContainsFunc(blocks, func(b *hcl.Block) bool { return b.Type == "_" })
}

func nestedBlockType(b *hclsyntax.Block) string {
	if b.Type == "dynamic" && len(b.Labels) == 1 {
		return b.Labels[0]
	}
	return b.Type
}

// Clone the body, not the parsed attributes: their ranges identify the supplying file.
func mergeNative(base, override *hclsyntax.Body, lifecycle, escape bool) *hclsyntax.Body {
	merged := *base
	merged.Attributes = hclsyntax.Attributes{} // A body with a syntax error has none.
	maps.Copy(merged.Attributes, base.Attributes)
	maps.Copy(merged.Attributes, override.Attributes)
	replaced := map[string]bool{}
	for _, b := range override.Blocks {
		replaced[nestedBlockType(b)] = true
	}
	merged.Blocks = nil
	mergeBody := func(kind string) bool { return lifecycle && kind == "lifecycle" || escape && kind == "_" }
	prior := map[string]*hclsyntax.Block{}
	for _, b := range base.Blocks {
		if mergeBody(b.Type) {
			prior[b.Type] = b
		}
		if !replaced[nestedBlockType(b)] {
			merged.Blocks = append(merged.Blocks, b)
		}
	}
	for _, b := range override.Blocks {
		if old := prior[b.Type]; old != nil {
			block := *old
			block.Body = mergeNative(old.Body, b.Body, false, false)
			b = &block
		}
		merged.Blocks = append(merged.Blocks, b)
	}
	return &merged
}

var singletonSettings = languageSchema("", "required_providers backend:type cloud")

// Duplicates within the base configuration or a single override file cannot
// be repaired by applying a later override. Different override files can merge.
func (m *module) checkSettingCopies(body hcl.Body, seen map[string]hcl.Range, prefix string) {
	content, _, _ := body.PartialContent(singletonSettings)
	for _, b := range content.Blocks {
		key := prefix + b.Type
		if prev, ok := seen[key]; ok {
			m.add("TFCK_DUPLICATE", "error", "Duplicate "+b.Type+" block", b.DefRange, prev)
		} else {
			seen[key] = b.DefRange
		}
	}
}

func mergeTerraform(base []hcl.Body, override hcl.Body) hcl.Body {
	// Terraform settings have a closed outer schema even when their bodies are JSON.
	schema := languageBodies["terraform"]
	over, rest, ds := override.PartialContent(schema)
	if ds.HasErrors() {
		return nil
	}
	parts := []hcl.Body{rest}
	omit := &hcl.BodySchema{}
	for name := range over.Attributes {
		omit.Attributes = append(omit.Attributes, hcl.AttributeSchema{Name: name})
	}
	backend := func(kind string) bool { return kind == "backend" || kind == "cloud" || kind == "state_store" }
	if slices.ContainsFunc(over.Blocks, func(b *hcl.Block) bool { return backend(b.Type) }) {
		for _, header := range schema.Blocks {
			if backend(header.Type) {
				omit.Blocks = append(omit.Blocks, header)
			}
		}
	}
	var requirements hcl.Attributes
	if slices.ContainsFunc(over.Blocks, func(b *hcl.Block) bool { return b.Type == "required_providers" }) {
		omit.Blocks = append(omit.Blocks, hcl.BlockHeaderSchema{Type: "required_providers"})
		requirements = hcl.Attributes{}
	}
	for _, body := range base {
		taken, remaining, ds := body.PartialContent(omit)
		if ds.HasErrors() {
			return nil
		}
		for _, req := range taken.Blocks.OfType("required_providers") {
			attrs, ds := req.Body.JustAttributes()
			if ds.HasErrors() {
				return nil
			}
			maps.Copy(requirements, attrs)
		}
		parts = append(parts, remaining)
	}
	for i, b := range over.Blocks {
		if b.Type == "required_providers" {
			attrs, ds := b.Body.JustAttributes()
			if ds.HasErrors() {
				return nil
			}
			maps.Copy(requirements, attrs)
			copy := *b
			copy.Body = settingsBody{attributes: requirements, at: b.Body.MissingItemRange()}
			over.Blocks[i] = &copy
		}
	}
	parts = append(parts, settingsBody{attributes: over.Attributes, blocks: over.Blocks, at: override.MissingItemRange()})
	return hcl.MergeBodies(parts)
}

// Already-decoded Terraform settings, carrying the original per-entry ranges.
type settingsBody struct {
	attributes hcl.Attributes
	blocks     hcl.Blocks
	at         hcl.Range
}

func (b settingsBody) MissingItemRange() hcl.Range { return b.at }
func (b settingsBody) JustAttributes() (hcl.Attributes, hcl.Diagnostics) {
	return maps.Clone(b.attributes), nil
}
func (b settingsBody) Content(schema *hcl.BodySchema) (*hcl.BodyContent, hcl.Diagnostics) {
	c, _, ds := b.PartialContent(schema)
	return c, ds
}
func (b settingsBody) PartialContent(schema *hcl.BodySchema) (*hcl.BodyContent, hcl.Body, hcl.Diagnostics) {
	c := &hcl.BodyContent{Attributes: hcl.Attributes{}, MissingItemRange: b.at}
	left := settingsBody{attributes: maps.Clone(b.attributes), at: b.at}
	for _, a := range schema.Attributes {
		if attr := b.attributes[a.Name]; attr != nil {
			c.Attributes[a.Name] = attr
			delete(left.attributes, a.Name)
		}
	}
	for _, block := range b.blocks {
		if slices.ContainsFunc(schema.Blocks, func(h hcl.BlockHeaderSchema) bool { return h.Type == block.Type }) {
			c.Blocks = append(c.Blocks, block)
		} else {
			left.blocks = append(left.blocks, block)
		}
	}
	return c, left, nil
}
