package analysis

import (
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

// compareReplacements reports changed arguments that the provider can only
// apply by destroying the object and creating another. Both revisions are
// evaluated in sessions of their own, so nothing found there is reported twice.
func (m *module) compareReplacements(base string) {
	if len(m.Replacing) == 0 {
		return
	}
	load := func(root string) map[string]*objectEntry {
		opt := Options{Root: root, Provider: m.Provider}.withShared()
		s := &session{Options: opt, rootDir: root, ctx: m.ctx, sources: map[string][]byte{}, seen: map[string]bool{}, budget: m.budget}
		top := s.newModule(nil, ".", "", nil)
		out := map[string]*objectEntry{}
		if top.read() == nil {
			top.resources(out, "", 0)
		}
		return out
	}
	before, after := load(base), load(m.rootDir)
	for _, address := range sorted(after) {
		old, now := before[address], after[address]
		if old == nil || old.kind != now.kind || m.ctx.Err() != nil {
			continue
		}
		was, is := old.owner.attributesOf(old.block.Body), now.owner.attributesOf(now.block.Body)
		resource := now.owner.resourceSchema(now.block, is)
		if resource != old.owner.resourceSchema(old.block, was) {
			continue
		}
		for _, name := range m.Replacing[resource] {
			a := is[name]
			if a == nil || ignoresChanges(now.owner, now.block, name) {
				continue
			}
			details, changed := changedArgument(old, now, was[name], a, m.Provider.FieldType(resource, name))
			if changed {
				m.addDetails(details, "TFCK_REPLACE", "warning",
					"Changing "+name+" since the base revision replaces "+address+": the plan destroys the object and creates another", a.Expr.Range())
			}
		}
	}
}

// resources lists managed resources with the module that can evaluate them.
func (m *module) resources(out map[string]*objectEntry, prefix string, depth int) {
	for _, key := range sorted(m.items) {
		d := m.items[key]
		switch {
		case d.block == nil:
		case d.block.Type == "resource":
			address := joinAddress(prefix, key)
			out[address] = &objectEntry{address: address, kind: d.block.Labels[0], owner: m, block: d.block}
		case d.block.Type == "module" && depth < 16:
			attrs := m.moduleAttributes(d.block)
			prev := m.current
			m.current = d
			child := m.child(d.block, attrs, bindings{
				"each":  cty.ObjectVal(bindings{"key": cty.UnknownVal(cty.String), "value": cty.DynamicVal}),
				"count": cty.ObjectVal(bindings{"index": cty.UnknownVal(cty.Number)}),
			})
			m.current = prev
			if child != nil {
				child.resources(out, joinAddress(prefix, key), depth+1)
			}
		}
	}
}

func ignoresChanges(m *module, b *hcl.Block, name string) bool {
	for _, life := range m.blocksOf(b.Body, "lifecycle") {
		a := m.attributesOf(life.Body)["ignore_changes"]
		if a == nil {
			continue
		}
		items, ds := hcl.ExprList(a.Expr)
		if ds.HasErrors() || slices.ContainsFunc(items, func(e hcl.Expression) bool {
			tr, ds := staticTraversal(e)
			return ds.HasErrors() || tr.RootName() == name
		}) {
			return true // This includes ignore_changes = all.
		}
	}
	return false
}

// changedArgument compares known values, or templates that differ only in
// their literal parts. Other unknown values may be equal.
func changedArgument(old, now *objectEntry, was, is *hcl.Attribute, t cty.Type) (provider.Details, bool) {
	if was == nil {
		return provider.Details{}, false // A new argument can match what the provider chose before.
	}
	scope := bindings{"each": cty.DynamicVal, "count": cty.DynamicVal, "self": cty.DynamicVal}
	x, y := old.owner.valueForMarks(was.Expr, scope), now.owner.valueForMarks(is.Expr, scope)
	if x.ContainsMarked() || y.ContainsMarked() {
		return provider.Details{}, false
	}
	if x.IsWhollyKnown() && y.IsWhollyKnown() {
		a, err := convert.Convert(x, t)
		b, err2 := convert.Convert(y, t)
		if err != nil || err2 != nil || a.IsNull() || b.IsNull() {
			return provider.Details{}, false
		}
		details := provider.Details{}
		if was, is := provider.Display(a), provider.Display(b); was != "" && is != "" {
			details.Actual = is + ", was " + was
		}
		return details, !a.RawEquals(b)
	}
	a, ok := templateText(old.owner, was.Expr)
	b, ok2 := templateText(now.owner, is.Expr)
	return provider.Details{}, ok && ok2 && a.references == b.references && a.literals != b.literals
}

type templateParts struct{ literals, references string }

func templateText(m *module, e hcl.Expression) (out templateParts, ok bool) {
	t, ok := unparen(e).(*hclsyntax.TemplateExpr)
	if !ok {
		return out, false
	}
	for _, part := range t.Parts {
		if lit, isLiteral := part.(*hclsyntax.LiteralValueExpr); isLiteral {
			if lit.Val.Type() != cty.String {
				return out, false
			}
			out.literals += lit.Val.AsString() + "\x00"
			continue
		}
		path := attrPath(part)
		if path == "" || strings.HasPrefix(path, "local.") {
			return out, false // The reference itself may have changed.
		}
		out.references += path + "\x00"
		out.literals += "\x01"
	}
	return out, true
}
