package analysis

import (
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

func (m *module) resourceSchema(b *hcl.Block, attrs hcl.Attributes) string {
	name := b.Labels[0]
	address := m.resourceProvider(name, attrs["provider"])
	if b.Type != "resource" {
		name = b.Type + "." + name
	}
	return provider.ResourceKey(address, name)
}

func (m *module) resourceMetadata(b *hcl.Block) (*hcl.BodyContent, hcl.Body) {
	schema := resourceMeta
	if b.Type != "resource" {
		schema = readOnlyMeta
	}
	content, config := m.configBody(b.Body, schema)
	attrs := content.Attributes
	var lives hcl.Blocks
	var connection *hcl.Block
	for _, nested := range content.Blocks {
		switch nested.Type {
		case "lifecycle":
			lives = append(lives, nested)
		case "connection":
			if connection != nil {
				m.add("TFCK_DUPLICATE", "error", "Duplicate connection block", nested.DefRange, connection.DefRange)
			}
			connection = nested
		case "provisioner":
			m.provisionerMetadata(nested)
		case "locals":
			m.add("TFCK_BLOCK", "error", "Reserved block type in resource declaration", nested.TypeRange)
		}
	}
	m.lifecycleSyntax(b, attrs, lives)
	m.providerReference(b, attrs)
	return content, m.nativeConfig(config, m.resourceSchema(b, attrs))
}

func (m *module) providerReference(b *hcl.Block, attrs hcl.Attributes) {
	if a := attrs["provider"]; a != nil {
		if ref := providerRef(a.Expr); ref == "" {
			m.add("TFCK_META", "error", "Expected a provider configuration reference", a.Expr.Range())
		}
	} else if local, _, _ := strings.Cut(b.Labels[0], "_"); provider.ImpliedSource(local) == "" {
		m.add("TFCK_NAME", "error", "Invalid implied provider local name", b.LabelRanges[0])
	}
}

func (m *module) provisionerMetadata(b *hcl.Block) {
	attrs := m.attributesOf(b.Body)
	for name, allowed := range map[string][]string{"when": {"create", "destroy"}, "on_failure": {"continue", "fail"}} {
		if a := attrs[name]; a != nil {
			keyword := hcl.ExprAsKeyword(a.Expr)
			if keyword == "" {
				if v, ds := a.Expr.Value(nil); !ds.HasErrors() && v.IsKnown() && !v.IsNull() && v.Type() == cty.String {
					keyword = v.AsString() // Legacy quoted keywords are still valid.
				}
			}
			if !slices.Contains(allowed, keyword) {
				m.add("TFCK_META", "error", name+" requires one of: "+strings.Join(allowed, ", "), a.Expr.Range())
			}
		}
	}
}

func (m *module) lifecycleSyntax(b *hcl.Block, attrs hcl.Attributes, lives hcl.Blocks) {
	schema := managedLife
	if b.Type != "resource" {
		schema = dataLife
	}
	for i, life := range lives {
		if i > 0 {
			m.add("TFCK_DUPLICATE", "error", "Duplicate lifecycle block", life.DefRange, lives[0].DefRange)
		}
		content := m.languageBody(life.Body, schema)
		for _, name := range []string{"create_before_destroy", "prevent_destroy", "destroy"} {
			m.constant(content.Attributes[name], cty.Bool, false)
		}
		if a := content.Attributes["ignore_changes"]; a != nil && hcl.ExprAsKeyword(a.Expr) != "all" {
			m.ignoreChanges(a.Expr, m.Provider.Type(m.resourceSchema(b, attrs)))
		}
		if a := content.Attributes["replace_triggered_by"]; a != nil {
			m.replaceTriggeredBy(a.Expr)
		}
		for _, nested := range content.Blocks {
			if nested.Type == "action_trigger" {
				m.actionTriggerSyntax(nested)
			} else {
				m.conditionSyntax(nested, b)
			}
		}
	}
}

func (m *module) actionTriggerSyntax(b *hcl.Block) {
	attrs := m.languageBody(b.Body, actionTrigger).Attributes
	for _, key := range []string{"events", "actions"} {
		if a := attrs[key]; a != nil {
			items, ds := hcl.ExprList(a.Expr)
			if ds.HasErrors() || len(items) == 0 {
				m.add("TFCK_META", "error", key+" requires a nonempty static list", a.Expr.Range())
			}
			for _, expr := range items {
				if key == "events" {
					switch hcl.ExprAsKeyword(expr) {
					case "before_create", "after_create", "before_update", "after_update", "before_destroy", "after_destroy":
					default:
						m.add("TFCK_META", "error", "Invalid action trigger event keyword", expr.Range())
					}
				} else {
					m.checkActionReference(expr)
					m.actionTriggers = append(m.actionTriggers, triggeredAction{m.current, expr})
				}
			}
		}
	}
	if a := attrs["condition"]; a != nil {
		m.checkReferenceExpr(a.Expr, nil)
	}
	if a := attrs["on_failure"]; a != nil { // Terraform 1.16.
		switch hcl.ExprAsKeyword(a.Expr) {
		case "halt", "taint", "continue":
		default:
			m.addDetails(provider.Details{Expected: "halt, taint or continue"}, "TFCK_META", "error", "Invalid on_failure keyword", a.Expr.Range())
		}
	}
}

func (m *module) checkActionReference(expr hcl.Expression) {
	r := expr.Range()
	if raw, at, ok := jsonExpression(expr); ok {
		parsed, ds := hclsyntax.ParseExpression([]byte(raw), at.Filename, at.Start)
		if !ds.HasErrors() {
			expr = parsed
		}
	}
	found := false
	for _, tr := range expr.Variables() {
		if len(tr) == 2 && (tr.RootName() == "each" && traversalName(tr[1]) == "key" || tr.RootName() == "count" && traversalName(tr[1]) == "index") {
			continue
		}
		if key := actionReference(tr); key != "" {
			found = true
			if m.items[key] == nil {
				where := r
				if !strings.HasSuffix(r.Filename, ".tf.json") {
					where = tr.SourceRange()
				}
				m.undeclared(key, where)
			}
		} else {
			m.add("TFCK_META", "error", "Invalid reference in action trigger", r)
			return
		}
	}
	if !found {
		m.add("TFCK_META", "error", "Expected an action reference", r)
	}
}

func actionReference(tr hcl.Traversal) string {
	if len(tr) < 3 || len(tr) > 4 || tr.RootName() != "action" {
		return ""
	}
	if len(tr) == 4 {
		index, ok := tr[3].(hcl.TraverseIndex)
		if !ok || index.Key.IsNull() {
			return ""
		}
		switch index.Key.Type() {
		case cty.String:
		case cty.Number:
			if _, accuracy := index.Key.AsBigFloat().Int64(); accuracy != 0 {
				return ""
			}
		default:
			return ""
		}
	}
	typ, name := traversalName(tr[1]), traversalName(tr[2])
	if typ == "" || name == "" {
		return ""
	}
	return "action." + typ + "." + name
}

// Terraform still accepts quoted references in a few legacy positions.
func staticTraversal(e hcl.Expression) (hcl.Traversal, hcl.Diagnostics) {
	if str, ok := unparen(e).(*hclsyntax.TemplateExpr); ok && str.IsStringLiteral() {
		v, _ := str.Value(nil)
		return hclsyntax.ParseTraversalAbs([]byte(v.AsString()), e.Range().Filename, e.Range().Start)
	}
	return hcl.AbsTraversalForExpr(e)
}

func (m *module) ignoreChanges(e hcl.Expression, ty cty.Type) {
	items, ds := hcl.ExprList(e)
	if ds.HasErrors() {
		m.add("TFCK_LIFECYCLE_PATH", "error", "ignore_changes requires all or a static list of paths", e.Range())
		return
	}
	for _, item := range items {
		tr, ds := staticTraversal(item)
		if ds.HasErrors() {
			m.add("TFCK_LIFECYCLE_PATH", "error", "ignore_changes requires a static attribute path", item.Range())
			continue
		}
		if !ty.IsObjectType() {
			continue
		}
		path := append(hcl.Traversal{hcl.TraverseAttr{Name: tr.RootName(), SrcRange: tr[0].SourceRange()}}, tr[1:]...)
		if _, ds := path.TraverseRel(cty.UnknownVal(ty)); ds.HasErrors() {
			// Terraform accepts any index on a list of blocks.
			indexed := append(hcl.Traversal{}, path...)
			for i, step := range indexed {
				if x, ok := step.(hcl.TraverseIndex); ok && x.Key.Type() == cty.String {
					x.Key = cty.Zero
					indexed[i] = x
				}
			}
			if _, ds := indexed.TraverseRel(cty.UnknownVal(ty)); !ds.HasErrors() {
				m.add("TFCK_LIFECYCLE_PATH", "warning", "ignore_changes uses a text index on a list, so this path never matches", item.Range())
				continue
			}
			m.add("TFCK_LIFECYCLE_PATH", "error", "ignore_changes path does not exist in the resource schema", item.Range())
		}
	}
}

// Separate the declaration address from optional instance/attribute steps.
func resourceReference(tr hcl.Traversal) (string, int) {
	if len(tr) < 2 {
		return "", 0
	}
	switch tr.RootName() {
	case "var", "local", "module", "path", "terraform", "each", "count", "self", "ephemeral", "action", "list":
		return "", 0
	case "resource", "data":
		if len(tr) < 3 {
			return "", 0
		}
		first, okType := tr[1].(hcl.TraverseAttr)
		second, okName := tr[2].(hcl.TraverseAttr)
		if !okType || !okName {
			return "", 0
		}
		key := first.Name + "." + second.Name
		if tr.RootName() == "data" {
			key = "data." + key
		}
		return key, 3
	default:
		if name, ok := tr[1].(hcl.TraverseAttr); ok {
			return tr.RootName() + "." + name.Name, 2
		}
	}
	return "", 0
}

func (m *module) replaceTriggeredBy(e hcl.Expression) {
	items, ds := hcl.ExprList(e)
	if ds.HasErrors() {
		m.add("TFCK_LIFECYCLE_PATH", "error", "replace_triggered_by requires a static list", e.Range())
		return
	}
	for _, item := range items {
		original := item.Range()
		if strings.HasSuffix(original.Filename, ".tf.json") {
			v, ds := item.Value(nil)
			if ds.HasErrors() || !v.IsKnown() || v.IsNull() || v.Type() != cty.String {
				m.add("TFCK_LIFECYCLE_PATH", "error", "Expected a resource reference expression", original)
				continue
			}
			expr, ds := hclsyntax.ParseExpression([]byte(v.AsString()), original.Filename, original.Start)
			if ds.HasErrors() {
				m.add("TFCK_LIFECYCLE_PATH", "error", "Expected a resource reference expression", original)
				continue
			}
			item = expr
		}
		var address string
		var path hcl.Traversal
		valid := true
		for _, tr := range item.Variables() {
			if len(tr) == 2 && (tr.RootName() == "each" && traversalName(tr[1]) == "key" || tr.RootName() == "count" && traversalName(tr[1]) == "index") {
				continue
			}
			key, n := resourceReference(tr)
			if key == "" || address != "" {
				valid = false
				break
			}
			address, path = key, tr[n:]
			if len(path) == 0 {
				path = indexedTraversals(item)[tr.SourceRange()]
			}
		}
		if !valid || address == "" {
			m.add("TFCK_LIFECYCLE_PATH", "error", "replace_triggered_by requires a resource reference, optionally indexed by count.index or each.key", original)
			continue
		}
		if len(path) != 0 {
			if _, index := path[0].(hcl.TraverseIndex); index {
				path = path[1:]
			}
		}
		d := m.items[address]
		if d == nil && identifier(strings.SplitN(address, ".", 2)[0]) {
			var names []string
			for name := range m.items {
				names = append(names, name)
			}
			m.addDetails(provider.Details{Suggestion: closestName(address, names)}, "TFCK_REFERENCE", "error", "Undeclared reference "+address+". Terraform reports it only in the plan.", original)
			continue
		}
		if len(path) == 0 || d == nil || d.deferred || d.block == nil {
			continue
		}
		// Unlike ignore_changes, validate may not walk this trigger until plan.
		// Check only paths rejected by a known resource shape.
		ty := m.Provider.Type(m.resourceSchema(d.block, m.attributesOf(d.block.Body)))
		if ty.IsObjectType() && !validTriggerPath(ty, path) {
			m.add("TFCK_LIFECYCLE_PATH", "error", "replace_triggered_by path does not exist in the resource schema", original)
		}
	}
}

func validTriggerPath(ty cty.Type, path hcl.Traversal) bool {
	v := cty.UnknownVal(ty)
	for _, step := range path {
		if v.Type() == cty.DynamicPseudoType {
			break
		}
		if index, ok := step.(hcl.TraverseIndex); ok && index.Key == cty.NilVal {
			// A dynamic subscript cannot establish which field it selects.
			break
		}
		next, ds := step.TraversalStep(v)
		if ds.HasErrors() {
			return false
		}
		v = next
	}
	return true
}
