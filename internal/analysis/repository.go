package analysis

import (
	"context"
	"path"
	"path/filepath"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

// backendIdentity lists the settings that select a state object. A trailing ?
// marks an optional one.
var backendIdentity = map[string]string{
	"s3":         "bucket key workspace_key_prefix? endpoint? endpoints?",
	"gcs":        "bucket prefix?",
	"azurerm":    "storage_account_name container_name key",
	"http":       "address",
	"consul":     "path address? datacenter?",
	"cos":        "bucket prefix? key?",
	"oss":        "bucket prefix? key?",
	"kubernetes": "secret_suffix namespace? host? config_path? config_context?",
}

// stateIdentity returns "" unless every setting that selects the state is a
// known string.
func stateIdentity(kind string, setting func(string) cty.Value) string {
	fields, ok := backendIdentity[kind]
	if !ok {
		return ""
	}
	var id strings.Builder
	id.WriteString(kind)
	for field := range strings.FieldsSeq(fields) {
		name, optional := strings.CutSuffix(field, "?")
		v := setting(name)
		if v == cty.NilVal && optional {
			id.WriteString("\x00")
			continue
		}
		if v == cty.NilVal || v.IsMarked() || !v.IsKnown() || v.IsNull() || v.Type() != cty.String {
			return ""
		}
		id.WriteString("\x00" + name + "=" + strings.Trim(v.AsString(), "/"))
	}
	return id.String()
}

type stateOwner struct {
	module *module
	pos    hcl.Range
}

// CheckRepository looks for mistakes between root modules: two roots that write
// the same state, and reads of outputs that the producing root does not have.
// roots are relative to dir.
func CheckRepository(ctx context.Context, dir string, roots []string, disk *Disk) (Report, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return Report{}, err
	}
	opt := Options{Root: dir, Disk: disk}
	opt.Provider, err = provider.Load("", "")
	if err != nil {
		return Report{}, err
	}
	s := &session{Options: opt.withShared(), rootDir: dir, ctx: ctx, sources: map[string][]byte{}, seen: map[string]bool{}, report: Report{Version: "1.0", Diagnostics: []Diagnostic{}}, budget: 50000}
	var modules []*module
	owners := map[string]stateOwner{}
	for _, root := range roots {
		if err := ctx.Err(); err != nil {
			return Report{}, err
		}
		// Diagnose reports what is wrong inside a root. Read it in a session of
		// its own and keep only findings about the relation between roots.
		inner := &session{Options: s.Options, rootDir: dir, ctx: ctx, sources: s.sources, seen: map[string]bool{}, budget: 50000}
		m := inner.newModule(nil, filepath.FromSlash(root), "", map[string]input{})
		if err := m.read(); err != nil {
			return Report{}, err
		}
		modules = append(modules, m)
		if m.backend == nil {
			continue
		}
		attrs := attributes(m.backend.Body)
		id := stateIdentity(m.backend.Labels[0], func(name string) cty.Value {
			a := attrs[name]
			if a == nil {
				return cty.NilVal
			}
			v, ds := a.Expr.Value(nil)
			if ds.HasErrors() {
				return cty.DynamicVal
			}
			return v
		})
		if id == "" {
			continue
		}
		if prev, taken := owners[id]; taken {
			s.add("TFCK_BACKEND", "warning", "This root and "+path.Clean(filepath.ToSlash(prev.module.dir))+" use the same state, so applying one plans to destroy the objects of the other", m.backend.DefRange, prev.pos)
			continue
		}
		owners[id] = stateOwner{m, m.backend.DefRange}
	}
	for _, m := range modules {
		m.checkRemoteStates(s, owners)
	}
	return s.finish(), ctx.Err()
}

func (m *module) checkRemoteStates(s *session, owners map[string]stateOwner) {
	const prefix = "data.terraform_remote_state."
	producers := map[string]stateOwner{}
	for _, key := range sorted(m.items) {
		d := m.items[key]
		if !strings.HasPrefix(key, prefix) || d.block == nil {
			continue
		}
		attrs := attributes(d.block.Body)
		if attrs["backend"] == nil || attrs["config"] == nil || attrs["defaults"] != nil {
			continue
		}
		kind, _ := m.eval(attrs["backend"].Expr, nil).Unmark()
		config, _ := m.eval(attrs["config"].Expr, nil).Unmark()
		if !kind.IsKnown() || kind.IsNull() || kind.Type() != cty.String || !config.IsKnown() || config.IsNull() || !config.Type().IsObjectType() {
			continue
		}
		id := stateIdentity(kind.AsString(), func(name string) cty.Value {
			if !config.Type().HasAttribute(name) {
				return cty.NilVal
			}
			return config.GetAttr(name)
		})
		if owner, ok := owners[id]; ok && id != "" {
			producers[key] = owner
		}
	}
	if len(producers) == 0 {
		return
	}
	check := func(tr hcl.Traversal) {
		owner, ok := producers[referenceKey(tr)]
		if !ok || len(tr) < 5 || traversalName(tr[3]) != "outputs" {
			return
		}
		name := traversalName(tr[4])
		if name == "" || owner.module.items["output."+name] != nil {
			return
		}
		var outputs []string
		for _, o := range owner.module.outputs {
			outputs = append(outputs, strings.TrimPrefix(o, "output."))
		}
		s.addDetails(provider.Details{Suggestion: closestName(name, outputs)}, "TFCK_BACKEND", "error",
			"The root "+path.Clean(filepath.ToSlash(owner.module.dir))+" that writes this state has no output "+name, tr.SourceRange())
	}
	for _, key := range sorted(m.items) {
		d := m.items[key]
		if d.block == nil {
			for _, tr := range d.expr.Variables() {
				check(tr)
			}
		} else if body, ok := d.block.Body.(*hclsyntax.Body); ok {
			_ = hclsyntax.VisitAll(body, func(n hclsyntax.Node) hcl.Diagnostics {
				if x, ok := n.(*hclsyntax.ScopeTraversalExpr); ok {
					check(x.Traversal)
				}
				return nil
			})
		} else {
			for _, a := range attributes(d.block.Body) { // JSON
				for _, tr := range a.Expr.Variables() {
					check(tr)
				}
			}
		}
	}
}

// checkLockPlatforms warns about locked providers whose only hash is that of
// one platform. Hashes with the zh: scheme cover every published platform.
func (m *module) checkLockPlatforms(data []byte) {
	entry := m.Cache.parse(catalogLockName, data, func() (*hcl.File, hcl.Diagnostics) {
		return hclsyntax.ParseConfig(data, catalogLockName, hcl.InitialPos)
	})
	if entry.file == nil || entry.diagnostics.HasErrors() {
		return // Reported where the pins are used.
	}
	m.sources[catalogLockName] = data
	for _, b := range entry.file.Body.(*hclsyntax.Body).Blocks {
		a := b.Body.Attributes["hashes"]
		if b.Type != "provider" || len(b.Labels) != 1 || a == nil {
			continue
		}
		v, ds := a.Expr.Value(nil)
		if ds.HasErrors() || !v.CanIterateElements() || v.LengthInt() != 1 {
			continue
		}
		it := v.ElementIterator()
		it.Next()
		if _, hash := it.Element(); hash.Type() == cty.String && !hash.IsNull() && strings.HasPrefix(hash.AsString(), "h1:") {
			m.addDetails(provider.Details{Suggestion: "terraform providers lock -platform=linux_amd64 -platform=darwin_arm64"}, "TFCK_LOCK", "warning",
				"The lockfile has the hash of "+b.Labels[0]+" for one platform only, so terraform init fails on others", a.SrcRange)
		}
	}
}
