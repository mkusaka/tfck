package analysis

import (
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// Empty expansions have no runtime values. Declaration errors are still
// statically visible, including under try and can. Avoid evaluating the
// expression or inventing a synthetic provider instance.
func (m *module) checkStaticReferences(attrs hcl.Attributes, scope bindings) {
	for _, name := range sorted(attrs) {
		switch name {
		case "count", "for_each", "provider", "providers", "source", "version":
			continue
		}
		m.checkReferenceExpr(attrs[name].Expr, scope)
	}
}

func (m *module) checkReferenceExpr(expr hcl.Expression, scope bindings) {
	for _, tr := range expr.Variables() {
		if len(tr) < 2 {
			continue
		}
		root := tr.RootName()
		if _, ok := scope[root]; ok {
			continue
		}
		attr, ok := tr[1].(hcl.TraverseAttr)
		if !ok {
			continue
		}
		key := root + "." + attr.Name
		switch root {
		case "data", "ephemeral":
			if len(tr) < 3 {
				continue
			}
			item, ok := tr[2].(hcl.TraverseAttr)
			if !ok {
				continue
			}
			key += "." + item.Name
		case "var", "local", "module":
		default:
			continue
		}
		if m.items[key] == nil {
			m.add("TFCK_REFERENCE", "error", "Undeclared reference. try and can cannot catch an undeclared name.", tr.SourceRange())
		}
	}
}

// Nested provider arguments can have names such as source or version, so
// the top-level meta-argument exclusions do not apply inside these bodies.
func (m *module) checkNestedReferences(body hcl.Body, scope bindings) {
	native, ok := body.(*hclsyntax.Body)
	if !ok {
		return
	}
	for _, block := range native.Blocks {
		if m.ctx.Err() != nil {
			return
		}
		if block.Type == "dynamic" && len(block.Labels) == 1 {
			attrs := attributes(block.Body)
			if a := attrs["for_each"]; a != nil {
				m.checkReferenceExpr(a.Expr, scope)
			}
			// The iterator is visible only to labels and content.
			iter := dynamicIterator(block.Labels[0], attrs)
			inner := iteratorScope(scope, iter, cty.DynamicVal)
			if labels := attrs["labels"]; labels != nil {
				m.checkReferenceExpr(labels.Expr, inner)
			}
			m.checkNestedReferences(block.Body, inner)
			continue
		}
		if block.Type == "lifecycle" {
			// ignore_changes paths are relative to the resource, not declarations.
			attrs := attributes(block.Body)
			delete(attrs, "ignore_changes")
			m.checkStaticReferences(attrs, scope)
			m.checkNestedReferences(block.Body, scope)
			continue
		}
		m.checkNestedBody(block.Body, scope)
	}
}

func (m *module) checkNestedBody(body hcl.Body, scope bindings) {
	attrs := attributes(body)
	for _, name := range sorted(attrs) {
		m.checkReferenceExpr(attrs[name].Expr, scope)
	}
	m.checkNestedReferences(body, scope)
}
