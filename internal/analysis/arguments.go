package analysis

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/mkusaka/tfck/internal/provider"
)

// Arguments lists what can be set in a block, for completion. path names the
// nested blocks below a resource or data source. For a module call it lists
// the inputs of the module, and without labels the known types of a kind. The configuration can be incomplete.
func Arguments(ctx context.Context, opt Options, kind string, labels, path []string) []provider.Field {
	root, err := filepath.Abs(opt.Root)
	if err != nil || opt.Provider == nil {
		return nil
	}
	if canonical, err := filepath.EvalSymlinks(root); err == nil {
		root = canonical
	}
	s := &session{Options: opt.withShared(), rootDir: root, ctx: ctx, sources: map[string][]byte{}, seen: map[string]bool{}, budget: 50000}
	m := s.newModule(nil, ".", "", map[string]input{})
	if m.read() != nil {
		return nil
	}
	if len(labels) == 0 {
		var out []provider.Field
		if kind == "resource" || kind == "data" || kind == "ephemeral" {
			for _, name := range m.Provider.TypeNames(strings.TrimPrefix(kind, "resource")) {
				out = append(out, provider.Field{Name: name})
			}
		}
		return out
	}
	key := strings.Join(labels, ".")
	if kind != "resource" {
		key = kind + "." + key
	}
	d := m.items[key]
	if d == nil || d.block == nil || d.block.Type != kind {
		return nil
	}
	attrs := attributes(d.block.Body)
	var out []provider.Field
	meta := func(schema *hcl.BodySchema) {
		if len(path) > 0 {
			return
		}
		for _, a := range schema.Attributes {
			out = append(out, provider.Field{Name: a.Name, Required: a.Required})
		}
		for _, b := range schema.Blocks {
			if b.Type != "_" && b.Type != "locals" {
				out = append(out, provider.Field{Name: b.Type, Block: true})
			}
		}
	}
	switch kind {
	case "module":
		out = append(out, provider.Field{Name: "source", Required: true}, provider.Field{Name: "version"}, provider.Field{Name: "providers"}, provider.Field{Name: "count"}, provider.Field{Name: "for_each"}, provider.Field{Name: "depends_on"})
		child := m.loadChild(d.block, attrs, nil)
		if child == nil {
			return out
		}
		for _, key := range sorted(child.items) {
			name, ok := strings.CutPrefix(key, "var.")
			if !ok || child.items[key].block == nil {
				continue
			}
			input := attributes(child.items[key].block.Body)
			out = append(out, provider.Field{Name: name, Type: provider.TypeName(declaredConstraint(input["type"])), Required: input["default"] == nil})
		}
	case "resource":
		meta(resourceMeta)
	case "data", "ephemeral":
		meta(readOnlyMeta)
	default:
		return nil
	}
	if kind != "module" {
		out = append(out, m.Provider.Fields(m.resourceSchema(d.block, attrs), path)...)
	}
	return out
}
