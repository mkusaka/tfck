package analysis

import (
	"slices"
	"strings"

	version "github.com/hashicorp/go-version"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

// A trailing ! marks a required argument, and a colon separates a block label.
func languageSchema(args, blocks string) *hcl.BodySchema {
	s := &hcl.BodySchema{}
	for arg := range strings.FieldsSeq(args) {
		s.Attributes = append(s.Attributes, hcl.AttributeSchema{Name: strings.TrimSuffix(arg, "!"), Required: strings.HasSuffix(arg, "!")})
	}
	for block := range strings.FieldsSeq(blocks) {
		name, label, labeled := strings.Cut(block, ":")
		b := hcl.BlockHeaderSchema{Type: name}
		if labeled {
			b.LabelNames = []string{label}
		}
		s.Blocks = append(s.Blocks, b)
	}
	return s
}

var (
	languageBodies = map[string]*hcl.BodySchema{
		"variable":  languageSchema("type default description sensitive ephemeral nullable deprecated const", "validation"),
		"output":    languageSchema("value! type description sensitive ephemeral depends_on deprecated", "precondition"),
		"terraform": languageSchema("required_version language experiments", "required_providers backend:type cloud provider_meta:name state_store:type"),
		"action":    languageSchema("count for_each provider", "config"),
		"moved":     languageSchema("from! to!", ""),
		"removed":   languageSchema("from!", "lifecycle connection provisioner:type"),
		"import":    languageSchema("to! id identity for_each provider", ""),
		"check":     {Blocks: []hcl.BlockHeaderSchema{{Type: "data", LabelNames: []string{"type", "name"}}, {Type: "assert"}}},
	}
	conditionBody   = languageSchema("condition! error_message!", "")
	managedLife     = languageSchema("create_before_destroy prevent_destroy ignore_changes replace_triggered_by destroy", "precondition postcondition action_trigger")
	dataLife        = languageSchema("", "precondition postcondition")
	removedLife     = languageSchema("destroy", "")
	actionTrigger   = languageSchema("events! actions! condition on_failure", "")
	moduleMeta      = languageSchema("source! version providers count for_each depends_on", "_ lifecycle locals provider")
	providerMeta    = languageSchema("alias version count for_each depends_on source", "lifecycle _")
	resourceMeta    = languageSchema("count for_each provider depends_on", "lifecycle connection provisioner:type locals _")
	readOnlyMeta    = languageSchema("count for_each provider depends_on", "lifecycle locals _")
	cloudBody       = languageSchema("organization hostname token", "workspaces")
	workspacesBody  = languageSchema("name tags project", "")
	requirementKeys = []string{"source", "version", "configuration_aliases"}
)

func (m *module) languageBody(body hcl.Body, schema *hcl.BodySchema) *hcl.BodyContent {
	content, ds := m.contentOf(body, schema)
	var args, blocks []string
	for _, d := range ds {
		if d.Subject == nil || d.Severity != hcl.DiagError {
			m.diags(hcl.Diagnostics{d})
			continue
		}
		r := *d.Subject
		switch d.Summary {
		case "Unsupported argument", "Unsupported block type", "Extraneous JSON object property":
			if args == nil && blocks == nil {
				for _, a := range schema.Attributes {
					if content.Attributes[a.Name] == nil {
						args = append(args, a.Name)
					}
				}
				for _, b := range schema.Blocks {
					blocks = append(blocks, b.Type)
				}
			}
			code, message, candidates := "TFCK_ARGUMENT", "Unsupported argument", args
			if d.Summary == "Unsupported block type" {
				code, message, candidates = "TFCK_BLOCK", "Unsupported block type", blocks
			} else if d.Summary == "Extraneous JSON object property" {
				message, candidates = "Unsupported argument or block type", slices.Concat(args, blocks)
			}
			m.unsupportedName(code, message, m.nameAt(r), candidates, r)
		case "Missing required argument":
			// HCL's detail contains only the fixed schema argument name here.
			m.add("TFCK_REQUIRED", "error", d.Detail, r)
		default:
			m.diags(hcl.Diagnostics{d})
		}
	}
	return content
}

func (m *module) nameAt(r hcl.Range) string {
	src := m.sources[r.Filename]
	if r.Start.Byte < 0 || r.End.Byte < r.Start.Byte || r.End.Byte > len(src) {
		return ""
	}
	return strings.Trim(string(src[r.Start.Byte:r.End.Byte]), `"`)
}

func (m *module) unsupportedName(code, message, name string, candidates []string, r hcl.Range) {
	var details provider.Details
	if hclsyntax.ValidIdentifier(name) {
		message += " " + name
		details = provider.Names(name, slices.Values(candidates))
	}
	m.addDetails(details, code, "error", message, r)
}

// For bodies with arbitrary argument names, HCL still rejects nested blocks.
func (m *module) languageAttributes(body hcl.Body) hcl.Attributes {
	attrs, ds := body.JustAttributes()
	if _, native := body.(*hclsyntax.Body); native && ds.HasErrors() {
		// JustAttributes identifies only the first block. Keep the arbitrary
		// argument names but use Content to identify every unexpected block.
		schema := &hcl.BodySchema{}
		for name := range attrs {
			schema.Attributes = append(schema.Attributes, hcl.AttributeSchema{Name: name})
		}
		m.languageBody(body, schema)
	} else {
		m.diags(ds)
	}
	return attrs
}

func (m *module) declarationBody(b *hcl.Block) {
	if b.Type == "provider" {
		m.providerMetadata(b)
		return
	}
	schema := languageBodies[b.Type]
	if schema == nil {
		return
	}
	body := m.languageBody(b.Body, schema)
	attrs := body.Attributes
	for _, name := range []string{"description", "deprecated"} {
		m.constant(attrs[name], cty.String, false)
	}
	switch b.Type {
	case "variable":
		switch b.Labels[0] {
		case "source", "version", "providers", "count", "for_each", "depends_on", "lifecycle", "locals", "provider", "_":
			m.add("TFCK_NAME", "error", "Variable name is reserved in module calls", b.LabelRanges[0])
		}
	case "output":
		if a := attrs["deprecated"]; a != nil && m.parent == nil {
			m.add("TFCK_META", "error", "Root outputs cannot be deprecated", a.NameRange)
		}
	case "terraform":
		m.terraformSettings(attrs, body.Blocks)
		if a := attrs["language"]; a != nil && hcl.ExprAsKeyword(a.Expr) == "" {
			m.add("TFCK_META", "error", "language requires a bare edition keyword", a.Expr.Range())
		}
	case "import":
		if attrs["id"] == nil && attrs["identity"] == nil {
			m.add("TFCK_REQUIRED", "error", "Import requires id or identity", b.DefRange)
		} else if attrs["id"] != nil && attrs["identity"] != nil {
			m.add("TFCK_META", "error", "Import cannot use both id and identity", attrs["identity"].NameRange)
		}
	}
	asserts := 0
	var previousLifecycle *hcl.Block
	for _, child := range body.Blocks {
		switch child.Type {
		case "validation", "precondition", "assert":
			m.conditionSyntax(child, b)
			if child.Type == "assert" {
				asserts++
			}
		case "lifecycle": // removed lifecycle, not managed resource lifecycle
			if previousLifecycle != nil {
				m.add("TFCK_DUPLICATE", "error", "Duplicate lifecycle block", child.DefRange, previousLifecycle.DefRange)
			}
			previousLifecycle = child
			life := m.languageBody(child.Body, removedLife)
			m.constant(life.Attributes["destroy"], cty.Bool, false)
		case "required_providers", "backend", "cloud", "provider_meta":
			m.terraformSetting(child)
			if child.Type == "cloud" {
				m.cloudSettings(child)
			}
		}
	}
	if b.Type == "check" && asserts == 0 {
		m.add("TFCK_REQUIRED", "error", "Check requires at least one assert block", b.DefRange)
	}
}

// cloudSettings checks the one kind of backend that the language defines.
func (m *module) cloudSettings(b *hcl.Block) {
	constant := func(attrs hcl.Attributes) {
		for _, name := range sorted(attrs) {
			for _, tr := range attrs[name].Expr.Variables() {
				m.add("TFCK_META", "error", "A cloud block cannot refer to other objects", tr.SourceRange())
			}
		}
	}
	content := m.languageBody(b.Body, cloudBody)
	constant(content.Attributes)
	for _, w := range content.Blocks {
		attrs := m.languageBody(w.Body, workspacesBody).Attributes
		constant(attrs)
		if attrs["name"] != nil && attrs["tags"] != nil {
			m.add("TFCK_META", "error", "workspaces accepts name or tags, not both", attrs["tags"].NameRange)
		}
	}
}

func (m *module) conditionSyntax(b, owner *hcl.Block) {
	a := m.languageBody(b.Body, conditionBody).Attributes["condition"]
	if a == nil {
		return
	}
	refs := a.Expr.Variables()
	if len(refs) == 0 {
		m.add("TFCK_META", "error", "Condition must refer to an object in the configuration", a.Expr.Range())
	} else if b.Type == "validation" && !slices.ContainsFunc(refs, func(tr hcl.Traversal) bool {
		return referenceKey(tr) == "var."+owner.Labels[0]
	}) {
		m.add("TFCK_META", "error", "Validation must refer to the variable it validates", a.Expr.Range())
	}
}

func (m *module) constant(a *hcl.Attribute, ty cty.Type, allowNull bool) cty.Value {
	if a == nil {
		return cty.NilVal
	}
	v, ds := a.Expr.Value(nil)
	if !ds.HasErrors() && v.IsKnown() && (allowNull || !v.IsNull()) {
		if v, err := convert.Convert(v, ty); err == nil {
			return v
		}
	}
	m.add("TFCK_META", "error", a.Name+" requires a constant "+provider.TypeName(ty)+" value", a.Expr.Range())
	return cty.NilVal
}

func (m *module) providerMetadata(b *hcl.Block) {
	if !validProviderLocalName(b.Labels[0]) {
		m.add("TFCK_NAME", "error", "Invalid provider local name", b.LabelRanges[0])
	}
	content, _, ds := b.Body.PartialContent(providerMeta)
	m.diags(ds)
	if a := content.Attributes["alias"]; a != nil {
		if v := m.constant(a, cty.String, false); v != cty.NilVal && !hclsyntax.ValidIdentifier(v.AsString()) {
			m.add("TFCK_META", "error", "Invalid provider alias name", a.Expr.Range())
		}
	}
	m.versionConstraint(content.Attributes["version"])
	for _, name := range []string{"count", "for_each", "depends_on", "source"} {
		if a := content.Attributes[name]; a != nil {
			m.add("TFCK_ARGUMENT", "error", "Reserved provider argument "+name, a.NameRange)
		}
	}
	for _, b := range content.Blocks {
		if b.Type != "_" {
			m.add("TFCK_BLOCK", "error", "Reserved provider lifecycle block", b.TypeRange)
		}
	}
}

func (m *module) versionConstraint(a *hcl.Attribute) {
	if v := m.constant(a, cty.String, true); v != cty.NilVal && !v.IsNull() {
		m.checkVersion(v.AsString(), a.Expr.Range())
	}
}

func (m *module) checkVersion(value string, r hcl.Range) {
	if _, err := version.NewConstraint(value); err != nil {
		m.add("TFCK_META", "error", "Invalid version constraint", r)
	}
}

func validProviderLocalName(name string) bool {
	return name == strings.ToLower(name) && provider.ImpliedSource(name) != ""
}

func (m *module) terraformSetting(b *hcl.Block) {
	key := b.Type
	if b.Type == "provider_meta" {
		if !validProviderLocalName(b.Labels[0]) {
			m.add("TFCK_NAME", "error", "Invalid provider local name", b.LabelRanges[0])
		}
		key += "." + b.Labels[0]
		for _, a := range m.languageAttributes(b.Body) {
			if len(a.Expr.Variables()) != 0 {
				m.add("TFCK_META", "error", "Provider metadata cannot use variable references", a.Expr.Range())
			}
		}
	}
	if m.settings == nil {
		m.settings = map[string]hcl.Range{}
	}
	if prev, ok := m.settings[key]; ok {
		m.add("TFCK_DUPLICATE", "error", "Duplicate "+b.Type+" block", b.DefRange, prev)
	} else {
		m.settings[key] = b.DefRange
	}
	other := map[string]string{"backend": "cloud", "cloud": "backend"}[key]
	if prev, ok := m.settings[other]; ok {
		m.add("TFCK_META", "error", "Terraform cannot configure both backend and cloud", b.DefRange, prev)
	}
	if b.Type == "required_providers" {
		m.providerRequirementsSyntax(b.Body)
	}
}

func (m *module) providerRequirementsSyntax(body hcl.Body) {
	attrs := m.languageAttributes(body)
	for _, name := range sorted(attrs) {
		a := attrs[name]
		if !validProviderLocalName(name) {
			m.add("TFCK_META", "error", "Invalid provider local name", a.NameRange)
		}
		pairs, ds := hcl.ExprMap(a.Expr)
		if ds.HasErrors() {
			if v := m.constant(a, cty.String, false); v != cty.NilVal {
				m.checkVersion(v.AsString(), a.Expr.Range()) // Legacy string form.
			}
			continue
		}
		keys := make(map[string]bool, len(pairs))
		for _, pair := range pairs {
			key, ds := pair.Key.Value(nil)
			if !ds.HasErrors() && key.IsKnown() && !key.IsNull() && key.Type() == cty.String {
				keys[key.AsString()] = true
			}
		}
		for _, pair := range pairs {
			key, ds := pair.Key.Value(nil)
			if ds.HasErrors() || !key.IsKnown() || key.IsNull() || key.Type() != cty.String {
				m.add("TFCK_META", "error", "Expected a static provider requirement name", pair.Key.Range())
				continue
			}
			k := key.AsString()
			switch k {
			case "source", "version":
				v := m.requirementValue(pair.Value)
				if v == cty.DynamicVal {
					continue // Init-time input or expression unavailable.
				}
				if v == cty.NilVal || !v.IsKnown() || v.IsNull() || v.Type() != cty.String {
					m.add("TFCK_META", "error", k+" requires a constant string", pair.Value.Range())
				} else if k == "source" && provider.SourceAddress(v.AsString()) == "" {
					m.add("TFCK_META", "error", "Invalid provider source address", pair.Value.Range())
				} else if k == "version" {
					m.checkVersion(v.AsString(), pair.Value.Range())
				}
			case "configuration_aliases":
				items, ds := hcl.ExprList(pair.Value)
				m.diags(ds)
				for _, e := range items {
					tr, ds := hcl.AbsTraversalForExpr(e)
					if ds.HasErrors() || tr.RootName() != name {
						m.add("TFCK_META", "error", "Configuration alias must use this provider's local name", e.Range())
					}
				}
			default:
				var candidates []string
				for _, candidate := range requirementKeys {
					if !keys[candidate] {
						candidates = append(candidates, candidate)
					}
				}
				m.unsupportedName("TFCK_ARGUMENT", "Unsupported provider requirement", k, candidates, pair.Key.Range())
			}
		}
	}
}

func (m *module) unknownModuleArgument(name string) bool {
	attrs := m.parent.calls[m.caller.block.Labels[0]].attrs
	a := attrs[name]
	if a == nil {
		return false
	}
	var candidates []string
	for _, meta := range moduleMeta.Attributes {
		if attrs[meta.Name] == nil {
			candidates = append(candidates, meta.Name)
		}
	}
	for k := range m.items {
		if input, ok := strings.CutPrefix(k, "var."); ok && attrs[input] == nil {
			candidates = append(candidates, input)
		}
	}
	if suggestion, _ := provider.ClosestMatch(name, candidates); suggestion == "" {
		return false
	}
	m.unsupportedName("TFCK_ARGUMENT", "Unsupported module argument", name, candidates, a.NameRange)
	return true
}

func (m *module) moduleAttributes(b *hcl.Block) hcl.Attributes {
	meta, remain, ds := b.Body.PartialContent(moduleMeta)
	missingSource := false
	for _, d := range ds {
		if d.Summary == "Missing required argument" {
			missingSource = true
			m.add("TFCK_REQUIRED", "error", "Module requires source", b.DefRange)
		} else {
			m.diags(hcl.Diagnostics{d})
		}
	}
	attrs := meta.Attributes
	inputs := m.languageAttributes(remain)
	for k, a := range inputs {
		if missingSource {
			m.unsupportedName("TFCK_ARGUMENT", "Unexpected module argument without a source", k, []string{"source"}, a.NameRange)
		}
		attrs[k] = a
	}
	var escape *hcl.Block
	for _, nested := range meta.Blocks {
		if nested.Type != "_" {
			m.add("TFCK_BLOCK", "error", "Reserved block type in module call", nested.TypeRange)
			continue
		}
		if escape != nil {
			m.add("TFCK_DUPLICATE", "error", "Duplicate module escaping block", nested.DefRange, escape.DefRange)
			continue
		}
		escape = nested
		for k, a := range m.languageAttributes(nested.Body) {
			if prev := attrs[k]; prev != nil {
				m.add("TFCK_DUPLICATE", "error", "Duplicate module argument", a.NameRange, prev.NameRange)
				continue
			}
			attrs[k] = a
		}
	}
	// shortcut: check literal source and version only, until init-time
	// evaluation of const variables, locals and functions is available.
	source := ""
	for _, name := range []string{"source", "version"} {
		if a := attrs[name]; a != nil {
			m.constantSource(a)
		}
	}
	if a := attrs["source"]; a != nil {
		if v, ds := a.Expr.Value(nil); !ds.HasErrors() && v.IsKnown() {
			if v.IsNull() || v.Type() != cty.String || v.AsString() == "" {
				m.add("TFCK_META", "error", "Module source requires a nonempty string", a.Expr.Range())
			} else {
				source = v.AsString()
				m.moduleSource(source, a, attrs["version"])
			}
		}
	}
	if a := attrs["version"]; a != nil {
		if v, ds := a.Expr.Value(nil); !ds.HasErrors() && v.IsKnown() && !v.IsNull() {
			m.versionConstraint(a)
			if strings.HasPrefix(source, "./") || strings.HasPrefix(source, "../") {
				m.add("TFCK_META", "error", "Local modules cannot specify version", a.Expr.Range())
			}
		}
	}
	if a := attrs["providers"]; a != nil {
		pairs, ds := hcl.ExprMap(a.Expr)
		if ds.HasErrors() {
			m.add("TFCK_META", "error", "providers requires a static map", a.Expr.Range())
		}
		seen := map[string]hcl.Range{}
		for _, pair := range pairs {
			key := providerRef(pair.Key)
			if key == "" {
				m.add("TFCK_META", "error", "Expected a provider configuration reference", pair.Key.Range())
			} else if prev, ok := seen[key]; ok {
				m.add("TFCK_DUPLICATE", "error", "Duplicate provider configuration mapping", pair.Key.Range(), prev)
			} else {
				seen[key] = pair.Key.Range()
			}
			if providerRef(pair.Value) == "" {
				m.add("TFCK_META", "error", "Expected a provider configuration reference", pair.Value.Range())
			}
		}
	}
	return attrs
}
