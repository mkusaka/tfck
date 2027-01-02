package analysis

import (
	"context"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

// Needs is what a root uses and does not contain.
type Needs struct {
	Modules   []provider.ModuleCall // Calls without a matching installation.
	Installed map[string]string     // Directories of the others by key.
	Providers map[string]string     // Version constraints by source address.
}

// FindNeeds reads the declarations of a root and of the modules that it finds.
func FindNeeds(ctx context.Context, root string) (Needs, error) {
	out := Needs{Installed: map[string]string{}, Providers: map[string]string{}}
	root, err := filepath.Abs(root)
	if err != nil {
		return out, err
	}
	disk := new(Disk)
	if root, err = disk.evalSymlinks(root); err != nil {
		return out, err
	}
	reg, err := provider.Load("", "")
	if err != nil {
		return out, err
	}
	opt := Options{Root: root, Provider: reg, Disk: disk}.withShared()
	s := &session{Options: opt, rootDir: root, ctx: ctx, sources: map[string][]byte{}, seen: map[string]bool{}}
	top := s.newModule(nil, ".", "", map[string]input{})
	if err := top.read(); err != nil {
		return out, err
	}
	constraints := map[string]map[string]bool{}
	use := func(address string) {
		if address != "" && constraints[address] == nil {
			constraints[address] = map[string]bool{}
		}
	}
	remaining := 10000
	var visit func(*module)
	visit = func(m *module) {
		for address, reqs := range m.providerVersions {
			use(address)
			for _, r := range reqs {
				constraints[address][r.constraints.String()] = true
			}
		}
		m.usedProviders(use)
		for _, key := range sorted(m.items) {
			b := m.items[key].block
			if b == nil || b.Type != "module" || remaining == 0 || ctx.Err() != nil {
				continue
			}
			remaining--
			attrs := m.moduleAttributes(b)
			if call, remote := m.remoteCall(b, attrs); remote {
				dir := m.installedDir(call.Key, call.Source, attrs["version"])
				if dir == "" {
					out.Modules = append(out.Modules, call)
					continue
				}
				out.Installed[call.Key] = dir
			}
			if child := m.loadChild(b, attrs, nil); child != nil {
				visit(child)
			}
		}
	}
	visit(top)
	for address, texts := range constraints {
		out.Providers[address] = strings.Join(slices.Sorted(maps.Keys(texts)), ", ")
	}
	return out, ctx.Err()
}

func (m *module) remoteCall(b *hcl.Block, attrs hcl.Attributes) (call provider.ModuleCall, remote bool) {
	text := func(name string) string {
		if a := attrs[name]; a != nil {
			if v, ds := a.Expr.Value(nil); !ds.HasErrors() && v.IsKnown() && !v.IsNull() && v.Type() == cty.String {
				return v.AsString()
			}
		}
		return ""
	}
	source := text("source")
	if source == "" || strings.HasPrefix(source, "./") || strings.HasPrefix(source, "../") {
		return call, false
	}
	return provider.ModuleCall{Key: strings.ReplaceAll(m.prefix, "module.", "") + b.Labels[0], Source: source, Recorded: installedSource(source), Constraint: text("version")}, true
}
