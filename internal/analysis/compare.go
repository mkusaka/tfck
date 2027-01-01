package analysis

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

// An objectEntry is a resource or module call at its address without instance
// keys, such as module.app.aws_instance.web.
type objectEntry struct {
	address, parent, name string
	kind                  string // resource type, or module: and its source
	mode                  string // "", count or for_each
	owner                 *module
	block                 *hcl.Block
}

type inventory struct {
	entries map[string]*objectEntry
	opaque  []string // module calls whose content is not known here
	handled []string // addresses in moved and removed blocks
}

func under(address, prefix string) bool {
	return address == prefix || strings.HasPrefix(address, prefix+".")
}

func underAny(address string, prefixes []string) bool {
	for _, p := range prefixes {
		if under(address, p) {
			return true
		}
	}
	return false
}

func joinAddress(prefix, name string) string {
	if prefix == "" {
		return name
	}
	return prefix + "." + name
}

func (inv *inventory) add(m *module, prefix string, depth int) {
	for _, b := range m.stateBlocks {
		if b.Type != "moved" && b.Type != "removed" {
			continue
		}
		from := attributes(b.Body)["from"]
		if from == nil {
			continue
		}
		if a, _ := parseStateAddress(m.addressTraversal(from.Expr, nil)); a != nil {
			address := prefix
			for _, step := range a {
				address = joinAddress(address, step.name)
			}
			inv.handled = append(inv.handled, address)
		}
	}
	for _, key := range sorted(m.items) {
		d := m.items[key]
		if d.block == nil || d.block.Type != "resource" && d.block.Type != "module" {
			continue
		}
		attrs := m.attributesOf(d.block.Body)
		e := &objectEntry{address: joinAddress(prefix, key), parent: prefix, name: d.block.Labels[len(d.block.Labels)-1], kind: d.block.Labels[0], owner: m, block: d.block}
		for _, mode := range []string{"count", "for_each"} {
			if attrs[mode] != nil {
				e.mode = mode
			}
		}
		inv.entries[e.address] = e
		if d.block.Type == "resource" {
			continue
		}
		source := ""
		if a := attrs["source"]; a != nil {
			if v, ds := a.Expr.Value(nil); !ds.HasErrors() && v.Type() == cty.String && v.IsKnown() && !v.IsNull() {
				source = v.AsString()
			}
		}
		e.kind = "module:" + source
		var child *module
		if depth < 16 && (strings.HasPrefix(source, "./") || strings.HasPrefix(source, "../")) {
			child = m.loadChild(d.block, attrs, nil)
		}
		if child == nil {
			inv.opaque = append(inv.opaque, e.address)
			continue
		}
		inv.add(child, e.address, depth+1)
	}
}

// compareBase reports what the change from the base revision does to existing
// objects and callers. Neither revision's state is read, so an object may not
// exist, and every finding is a warning.
func (m *module) compareBase() {
	root, err := filepath.EvalSymlinks(m.Base) // Local modules must be below the real directory.
	if err != nil {
		return
	}
	opt := Options{Root: root, Provider: m.Provider}.withShared()
	s := &session{Options: opt, rootDir: root, ctx: m.ctx, sources: map[string][]byte{}, seen: map[string]bool{}}
	base := s.newModule(nil, ".", "", nil)
	if err := base.read(); err != nil {
		return // The root is new, or was not a directory.
	}
	before, after := &inventory{entries: map[string]*objectEntry{}}, &inventory{entries: map[string]*objectEntry{}}
	before.add(base, "", 0)
	after.add(m, "", 0)
	m.possible++
	defer func() { m.possible-- }()
	m.compareObjects(before, after)
	m.compareInterface(base)
	m.compareReplacements(root)
}

func (m *module) compareObjects(before, after *inventory) {
	matched := []string{}
	used := map[string]bool{}
	for _, modules := range []bool{true, false} {
		for _, address := range sorted(before.entries) {
			old := before.entries[address]
			if (old.block.Type == "module") != modules || underAny(address, after.handled) || underAny(address, matched) {
				continue
			}
			if e := after.entries[address]; e != nil {
				if expansionLosesInstances(old.mode, e.mode) {
					was, is := old.mode, e.mode
					if was == "" {
						was = "no expansion"
					}
					if is == "" {
						is = "no expansion"
					}
					m.addDetails(provider.Details{Expected: was, Actual: is, Suggestion: "Add moved blocks for the instances to keep"}, "TFCK_UNMOVED", "warning",
						"Instance keys changed since the base revision, so existing instances of "+address+" would be destroyed and created again", e.block.DefRange)
				}
				continue
			}
			if underAny(address, after.opaque) {
				continue
			}
			if e := renamed(old, before, after, used); e != nil {
				used[e.address] = true
				if modules {
					matched = append(matched, address)
				}
				m.addDetails(provider.Details{Suggestion: "moved { from = " + address + ", to = " + e.address + " }"}, "TFCK_UNMOVED", "warning",
					address+" is gone since the base revision and "+e.address+" is new. Without a moved block the plan destroys the object and creates another", e.block.DefRange)
			}
		}
	}
}

// renamed finds the new object that most likely replaces a removed one: the
// same name in another module, or a similar body in the same module.
func renamed(old *objectEntry, before, after *inventory, used map[string]bool) *objectEntry {
	var similar *objectEntry
	best := 0.5
	for _, address := range sorted(after.entries) {
		e := after.entries[address]
		if before.entries[address] != nil || used[address] || e.kind != old.kind || underAny(address, before.opaque) {
			continue
		}
		if e.parent != old.parent {
			if e.name == old.name && old.block.Type == "resource" {
				return e
			}
			continue
		}
		if score := similarity(old, e); score >= best && (similar == nil || score > best) {
			similar, best = e, score
		}
	}
	return similar
}

// similarity is the share of arguments with the same source text.
func similarity(a, b *objectEntry) float64 {
	texts := func(e *objectEntry) map[string]string {
		out := map[string]string{}
		if body, ok := e.block.Body.(*hclsyntax.Body); ok {
			src := e.owner.sources[body.SrcRange.Filename]
			for name, a := range body.Attributes {
				if r := a.Expr.Range(); r.End.Byte <= len(src) {
					out[name] = string(r.SliceBytes(src))
				}
			}
			for _, child := range body.Blocks {
				if r := child.Range(); r.End.Byte <= len(src) {
					out[child.Type+" "+strings.Join(child.Labels, " ")] = strings.Join(strings.Fields(string(r.SliceBytes(src))), " ")
				}
			}
		}
		return out
	}
	x, y := texts(a), texts(b)
	total, same := max(len(x), len(y)), 0
	for name, text := range x {
		if other, ok := y[name]; ok && other == text {
			same++
		}
	}
	if total == 0 {
		return 1
	}
	return float64(same) / float64(total)
}

// compareInterface applies to reusable modules. Callers outside the repository
// cannot be checked, so report what would break them.
func (m *module) compareInterface(base *module) {
	if len(m.sources) == 0 || len(m.providerConfigs) > 0 || len(base.providerConfigs) > 0 || m.hasBackend || base.hasBackend {
		return
	}
	at := func(d *decl) hcl.Range {
		r := hcl.Range{Filename: d.pos.Filename, Start: hcl.InitialPos, End: hcl.InitialPos}
		if m.sources[r.Filename] == nil {
			r.Filename = sorted(m.sources)[0]
		}
		return r
	}
	type removal struct {
		at   hcl.Range
		kind string
	}
	var order []removal
	removed := map[string][]string{}
	for _, key := range sorted(base.items) {
		old, now := base.items[key], m.items[key]
		if old.block == nil || old.block.Type != "variable" && old.block.Type != "output" {
			continue
		}
		if now == nil {
			r := at(old)
			kind := old.block.Type + "s"
			if removed[r.Filename+kind] == nil {
				order = append(order, removal{r, kind})
			}
			removed[r.Filename+kind] = append(removed[r.Filename+kind], old.block.Labels[0])
			continue
		}
		if old.block.Type == "output" {
			continue
		}
		before, after := base.attributesOf(old.block.Body), m.attributesOf(now.block.Body)
		if before["default"] != nil && after["default"] == nil {
			m.add("TFCK_INTERFACE", "warning", key+" became required since the base revision, which breaks callers that omit it", now.pos)
		}
		was, is := declaredConstraint(before["type"]), declaredConstraint(after["type"])
		if !was.HasDynamicTypes() && !is.HasDynamicTypes() && !was.Equals(is) && convert.GetConversionUnsafe(was.WithoutOptionalAttributesDeep(), is) == nil {
			m.addDetails(provider.Details{Expected: provider.TypeName(was), Actual: provider.TypeName(is)}, "TFCK_INTERFACE", "warning",
				"The type of "+key+" no longer accepts values of its type in the base revision", after["type"].Expr.Range())
		}
	}
	for _, x := range order {
		names := removed[x.at.Filename+x.kind]
		text := strings.Join(names[:min(len(names), 8)], ", ")
		if len(names) > 8 {
			text += fmt.Sprintf(" and %d more", len(names)-8)
		}
		m.add("TFCK_INTERFACE", "warning", "Removed "+x.kind+" since the base revision, which breaks callers that use them: "+text, x.at)
	}
	for _, key := range sorted(m.items) {
		d := m.items[key]
		if strings.HasPrefix(key, "var.") && d.block != nil && base.items[key] == nil && m.attributesOf(d.block.Body)["default"] == nil {
			m.add("TFCK_INTERFACE", "warning", key+" is new since the base revision and has no default, which breaks existing callers", d.pos)
		}
	}
}

func declaredConstraint(a *hcl.Attribute) cty.Type {
	if a == nil {
		return cty.DynamicPseudoType
	}
	ty, _, ds := typeexpr.TypeConstraintWithDefaults(a.Expr)
	if ds.HasErrors() {
		return cty.DynamicPseudoType
	}
	return ty
}
