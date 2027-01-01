package analysis

import (
	"fmt"
	"maps"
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
	if len(m.Source.Types) == 0 {
		return
	}
	type finding struct {
		details provider.Details
		at      hcl.Range
		labels  []string
		// prevent_destroy is set.
		protected bool
	}
	found := map[[2]string]*finding{}
	var order [][2]string
	compare := func(label string, before, after map[string]*objectEntry) {
		for _, address := range sorted(after) {
			if before[address] == nil || m.ctx.Err() != nil {
				continue
			}
			for name, c := range replacedBy(before[address], after[address], m.Source, m.Provider) {
				key := [2]string{address, name}
				f := found[key]
				if f == nil {
					f = &finding{details: c.details, at: c.at, protected: after[address].preventsDestroy()}
					found[key] = f
					order = append(order, key)
				} else if len(f.labels) == 0 {
					continue // It holds for every input.
				}
				if label != "" {
					f.labels = append(f.labels, label)
				}
			}
		}
	}
	old, now := m.revision(base), m.revision(m.rootDir)
	before, after := old.resources(nil), now.resources(nil)
	compare("", before, after)
	m.compareDefaults(before, after)
	environments := map[string]*assumption{}
	for _, a := range old.environments() {
		environments[a.label] = &a
	}
	for _, a := range now.environments() {
		if was := environments[a.label]; was != nil {
			compare(a.label, old.resources(was), now.resources(&a))
		}
	}
	slices.SortFunc(order, func(a, b [2]string) int { return slices.Compare(a[:], b[:]) })
	for _, key := range order {
		f := found[key]
		message := "Changing " + key[1] + " since the base revision replaces " + key[0] + ": the plan destroys the object and creates another"
		if f.protected {
			message = "Changing " + key[1] + " since the base revision replaces " + key[0] + ", but prevent_destroy makes such a plan fail"
		}
		if len(f.labels) > 0 {
			message += ", when " + strings.Join(f.labels[:min(len(f.labels), 4)], ", or when ")
			if n := len(f.labels) - 4; n > 0 {
				message += fmt.Sprintf(" and in %d more cases", n)
			}
		}
		m.addDetails(f.details, "TFCK_REPLACE", "warning", message, f.at)
	}
}

type revision struct {
	m    *module
	root string
}

func (m *module) revision(root string) revision { return revision{m, root} }

func (r revision) read(a *assumption) *module {
	opt := Options{Root: r.root, Provider: r.m.Provider, assume: a}.withShared()
	if r.root == r.m.rootDir {
		opt.Files = r.m.Files // Unsaved text in an editor.
	}
	s := &session{Options: opt, rootDir: r.root, ctx: r.m.ctx, sources: map[string][]byte{}, seen: map[string]bool{}, budget: r.m.budget}
	if a != nil {
		maps.Copy(s.sources, a.sources)
	}
	top := s.newModule(nil, ".", "", nil)
	if top.read() != nil {
		return nil
	}
	return top
}

func (r revision) resources(a *assumption) map[string]*objectEntry {
	out := map[string]*objectEntry{}
	if top := r.read(a); top != nil {
		top.resources(out, "", 0)
	}
	return out
}

// environments lists the variable files of a revision and, without any, the
// defaults that callers get by omitting inputs.
func (r revision) environments() []assumption {
	top := r.read(nil)
	if top == nil {
		return nil
	}
	defaults := map[string]input{}
	for _, key := range sorted(top.items) {
		name, ok := strings.CutPrefix(key, "var.")
		if d := top.items[key]; ok && d.block != nil {
			if a := top.attributesOf(d.block.Body)["default"]; a != nil {
				if v, ds := a.Expr.Value(nil); !ds.HasErrors() && v.IsWhollyKnown() {
					defaults[name] = input{v, a.Expr.Range(), a.Expr}
				}
			}
		}
	}
	files := top.variableFileAssumptions(defaults)
	if len(files) == 0 && len(defaults) > 0 {
		return []assumption{{label: "every input with a default is omitted", values: defaults}}
	}
	return files
}

func (e *objectEntry) preventsDestroy() bool {
	for _, life := range e.owner.blocksOf(e.block.Body, "lifecycle") {
		if a := e.owner.attributesOf(life.Body)["prevent_destroy"]; a != nil {
			v, ds := a.Expr.Value(nil)
			return !ds.HasErrors() && v.RawEquals(cty.True)
		}
	}
	return false
}

type replacement struct {
	details provider.Details
	at      hcl.Range
}

func replacedBy(old, now *objectEntry, facts provider.SourceFacts, schemas *provider.Registry) map[string]replacement {
	if old.kind != now.kind {
		return nil
	}
	was, is := old.owner.attributesOf(old.block.Body), now.owner.attributesOf(now.block.Body)
	resource := now.owner.resourceSchema(now.block, is)
	if resource != old.owner.resourceSchema(old.block, was) {
		return nil
	}
	out := map[string]replacement{}
	for _, path := range facts.Types[resource].Replace {
		root, _, _ := strings.Cut(path, ".")
		if ignoresChanges(now.owner, now.block, root) {
			continue
		}
		name, was, is := path, was, is
		if parent, last, ok := strings.CutLast(path, "."); ok {
			// Several blocks may have changed places, so only one can be compared.
			before, after := old.nested(parent), now.nested(parent)
			if len(before) != 1 || len(after) != 1 {
				continue
			}
			name, was, is = last, old.owner.attributesOf(before[0].Body), now.owner.attributesOf(after[0].Body)
		}
		a := is[name]
		if a == nil {
			continue
		}
		if details, changed := changedArgument(old, now, was[name], a, schemas.FieldType(resource, path)); changed {
			out[path] = replacement{details, a.Expr.Range()}
		}
	}
	return out
}

// nested returns the written blocks at a path, or none if a dynamic block can
// add more.
func (e *objectEntry) nested(path string) hcl.Blocks {
	at := hcl.Blocks{e.block}
	for name := range strings.SplitSeq(path, ".") {
		var next hcl.Blocks
		for _, b := range at {
			if slices.ContainsFunc(e.owner.blocksOf(b.Body, "dynamic"), func(d *hcl.Block) bool { return len(d.Labels) == 1 && d.Labels[0] == name }) {
				return nil
			}
			next = append(next, e.owner.blocksOf(b.Body, name)...)
		}
		at = next
	}
	return at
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

// compareDefaults reports arguments that are left out and whose default in the
// provider changes with its locked version. The configuration stays the same,
// but the next plan does not.
func (m *module) compareDefaults(before, after map[string]*objectEntry) {
	modules := map[string]bool{"": true}
	for address := range before {
		modules[moduleOf(address)] = true
	}
	for _, address := range sorted(after) {
		e := after[address]
		if before[address] == nil && modules[moduleOf(address)] {
			continue // The resource is new. An unknown module may be installed only now.
		}
		attrs := e.owner.attributesOf(e.block.Body)
		resource := e.owner.resourceSchema(e.block, attrs)
		source := resource[:strings.LastIndexByte(resource, '/')]
		was, is := m.BaseSource.Versions[source], m.Source.Versions[source]
		if was == "" || is == "" || was == is {
			continue
		}
		old, now := m.BaseSource.Types[resource], m.Source.Types[resource]
		for _, path := range sorted(now.Defaults) {
			value, known := old.Defaults[path]
			root, _, _ := strings.Cut(path, ".")
			if !known || value == "" || now.Defaults[path] == "" || value == now.Defaults[path] || ignoresChanges(e.owner, e.block, root) {
				continue // Without a default the service chooses, in either version.
			}
			name, blocks := path, hcl.Blocks{e.block}
			if before, after, ok := strings.CutLast(path, "."); ok {
				name, blocks = after, e.nested(before)
			}
			omits := slices.IndexFunc(blocks, func(b *hcl.Block) bool {
				a := e.owner.attributesOf(b.Body)[name]
				if a == nil {
					return true
				}
				v := e.owner.valueForMarks(a.Expr, bindings{"each": cty.DynamicVal, "count": cty.DynamicVal})
				return v.IsNull() && !v.IsMarked()
			})
			if omits < 0 {
				continue
			}
			effect := "updates"
			if slices.Contains(now.Replace, path) {
				effect = "replaces"
			}
			at := blocks[omits].DefRange
			if call, _, installed := strings.Cut(strings.TrimPrefix(address, "module."), "."); installed && strings.HasPrefix(address, "module.") && inInstalledModule(at.Filename) {
				if d := m.items["module."+call]; d != nil {
					at = d.pos // The caller cannot edit installed code.
				}
			}
			m.addDetails(provider.Details{Actual: now.Defaults[path] + ", was " + value}, "TFCK_PROVIDER_DEFAULT", "warning",
				"The default of "+path+" changes between versions "+was+" and "+is+" of "+strings.TrimPrefix(source, "registry.terraform.io/")+", which "+effect+" "+address+" unless the argument is set", at)
		}
	}
}

// moduleOf returns the module part of a resource address.
func moduleOf(address string) string {
	parts := strings.Split(address, ".")
	return strings.Join(parts[:len(parts)-2], ".")
}
