package analysis

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	hjson "github.com/hashicorp/hcl/v2/json"
	"github.com/mkusaka/tfck/internal/builtin"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

type input struct {
	v    cty.Value
	r    hcl.Range
	expr hcl.Expression
}
type decl struct {
	origin       string
	nonEmpty     bool
	nonNull      bool
	defaults     *typeexpr.Defaults
	invalid      bool
	block        *hcl.Block
	expr         hcl.Expression
	pos          hcl.Range
	active, done bool
	val          cty.Value
	deps         map[string]bool
}
type module struct {
	*session
	dir, prefix string
	parent      *module
	base        *hcl.EvalContext
	items       map[string]*decl
	inputs      map[string]input
	current     *decl
	checks      []*hcl.Block
}

func sorted[T any](m map[string]T) []string { return slices.Sorted(maps.Keys(m)) }
func Analyze(ctx context.Context, opt Options) (Report, error) {
	if opt.Root == "" {
		opt.Root = "."
	}
	if opt.Provider == nil {
		opt.Provider, _ = provider.Load("", "")
	}
	s := &session{Options: opt, ctx: ctx, sources: map[string][]byte{}, seen: map[string]bool{}, report: Report{Version: "1.0", Diagnostics: []Diagnostic{}}, budget: 50000}
	m := s.newModule(nil, ".", "", map[string]input{})
	if err := m.read(); err != nil {
		return Report{}, err
	}
	paths := []string{}
	if opt.Concrete {
		entries, _ := os.ReadDir(opt.Root)
		for _, name := range []string{"terraform.tfvars", "terraform.tfvars.json"} {
			for _, f := range entries {
				if f.Name() == name && f.Type().IsRegular() {
					paths = append(paths, name)
				}
			}
		}
		for _, f := range entries {
			if f.Type().IsRegular() && (strings.HasSuffix(f.Name(), ".auto.tfvars") || strings.HasSuffix(f.Name(), ".auto.tfvars.json")) {
				paths = append(paths, f.Name())
			}
		}
	}
	for _, path := range append(paths, opt.Vars...) {
		if !filepath.IsAbs(path) {
			path = filepath.Join(opt.Root, path)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return Report{}, errors.New("cannot read variable file")
		}
		f := s.parse(filepath.Base(path), b)
		if f == nil {
			continue
		}
		attrs, ds := f.Body.JustAttributes()
		s.diags(ds)
		for k, a := range attrs {
			v, ds := a.Expr.Value(nil)
			s.diags(ds)
			m.inputs[k] = input{v, a.Expr.Range(), a.Expr}
		}
	}
	m.run()
	if opt.Query != "" {
		e, ds := hclsyntax.ParseExpression([]byte(opt.Query), "<query>", hcl.InitialPos)
		s.diags(ds)
		if !ds.HasErrors() {
			v := m.eval(e, nil)
			n := s.node("query", v, e.Range(), nil)
			n.Kind = "query"
			if !n.Sensitive && m.fact(e, nil).NonNull {
				n.Nullability = "non_null"
			}
			s.report.Answer = &n
		}
	}
	return s.finish(), ctx.Err()
}
func (s *session) newModule(parent *module, dir, prefix string, inputs map[string]input) *module {
	base := &hcl.EvalContext{Variables: map[string]cty.Value{
		"path":      cty.ObjectVal(map[string]cty.Value{"root": cty.StringVal("."), "module": cty.StringVal(dir), "cwd": cty.UnknownVal(cty.String)}),
		"terraform": cty.ObjectVal(map[string]cty.Value{"workspace": cty.UnknownVal(cty.String)})}, Functions: builtin.Scope(filepath.Join(s.Root, dir))}
	return &module{s, dir, prefix, parent, base, map[string]*decl{}, inputs, nil, nil}
}
func (s *session) parse(name string, b []byte) *hcl.File {
	name = filepath.ToSlash(name)
	s.sources[name] = b
	f, ds := s.Cache.parse(name, b, func() (*hcl.File, hcl.Diagnostics) {
		if strings.HasSuffix(name, ".json") {
			return hjson.Parse(b, name)
		}
		return hclsyntax.ParseConfig(b, name, hcl.InitialPos)
	})
	s.diags(ds)
	return f
}

var top = hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{
	{Type: "variable", LabelNames: []string{"name"}}, {Type: "locals"}, {Type: "output", LabelNames: []string{"name"}},
	{Type: "resource", LabelNames: []string{"type", "name"}}, {Type: "data", LabelNames: []string{"type", "name"}},
	{Type: "module", LabelNames: []string{"name"}}, {Type: "terraform"}, {Type: "provider", LabelNames: []string{"type"}},
	{Type: "check", LabelNames: []string{"name"}}, {Type: "moved"}, {Type: "import"}, {Type: "removed"},
}}

func (m *module) read() error {
	files := map[string][]byte{}
	entries, err := os.ReadDir(filepath.Join(m.Root, m.dir))
	if err != nil && m.Files == nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || strings.HasPrefix(name, ".") || !(strings.HasSuffix(name, ".tf") || strings.HasSuffix(name, ".tf.json")) {
			continue
		}
		files[filepath.Join(m.dir, name)] = nil
	}
	for name, b := range m.Files {
		if filepath.Dir(name) == m.dir && filepath.IsLocal(name) {
			files[name] = b
		}
	}
	for _, name := range sorted(files) {
		if err := m.ctx.Err(); err != nil {
			return err
		}
		b := files[name]
		if b == nil {
			var err error
			b, err = os.ReadFile(filepath.Join(m.Root, name))
			if err != nil {
				return err
			}
		}
		f := m.parse(name, b)
		if f == nil || f.Body == nil {
			continue
		}
		body, ds := f.Body.Content(&top)
		m.diags(ds)
		if body == nil {
			continue
		}
		for _, b := range body.Blocks {
			key := strings.Join(b.Labels, ".")
			switch b.Type {
			case "locals":
				attrs, ds := b.Body.JustAttributes()
				m.diags(ds)
				for k, a := range attrs {
					m.insert("local."+k, &decl{expr: a.Expr, pos: a.Expr.Range()})
				}
				continue
			case "variable":
				key = "var." + key
			case "data", "module", "output":
				key = b.Type + "." + key
			case "resource":
			case "check":
				m.checks = append(m.checks, b)
				continue
			case "terraform":
				continue
			default:
				m.add("TFCK_SCOPE", "deferred", "Block validation unavailable", b.DefRange)
				continue
			}
			m.insert(key, &decl{block: b, pos: b.DefRange})
		}
	}
	return nil
}

// Validate each original label before joining it into a dotted address.
// In particular, JSON attribute names are arbitrary strings.
func (m *module) insert(k string, d *decl) {
	labels := []string{strings.TrimPrefix(k, "local.")}
	if d.block != nil {
		labels = d.block.Labels
	}
	for _, label := range labels {
		if !identifier(label) {
			m.add("TFCK_NAME", "error", "Invalid declaration identifier", d.pos)
			return
		}
	}
	if prev := m.items[k]; prev != nil {
		m.add("TFCK_DUPLICATE", "error", "Duplicate declaration", d.pos, prev.pos)
		return
	}
	if m.Trace {
		d.deps = map[string]bool{}
	}
	m.items[k] = d
}
func (m *module) run() cty.Value {
	out := map[string]cty.Value{}
	for _, k := range sorted(m.items) {
		if m.ctx.Err() != nil {
			return cty.DynamicVal
		}
		v := m.resolve(k)
		if name, ok := strings.CutPrefix(k, "output."); ok {
			out[name] = v
		}
	}
	for _, k := range sorted(m.inputs) {
		if m.items["var."+k] == nil {
			level := "warning"
			if m.parent != nil {
				level = "error"
			}
			m.add("TFCK_INPUT", level, "Undeclared module input", m.inputs[k].r)
		}
	}
	for _, b := range m.checks {
		m.conditions(b.Body, "assert", nil)
	}
	return cty.ObjectVal(out)
}
func (m *module) resolve(k string) cty.Value {
	d := m.items[k]
	if d == nil {
		return cty.DynamicVal
	}
	if m.Trace && m.current != nil && m.current != d {
		m.current.deps[m.prefix+k] = true
	}
	if d.done {
		return d.val
	}
	if d.active {
		m.add("TFCK_CYCLE", "error", "Cyclic dependency", d.pos)
		return cty.DynamicVal
	}
	address := m.address
	m.address = m.prefix + k
	prev := m.current
	m.current = d
	prior := m.possible
	if m.parent == nil {
		m.possible = 0
	}
	d.active = true
	before := m.report.Errors
	v := cty.DynamicVal
	if d.expr != nil {
		v = m.eval(d.expr, nil)
	} else {
		b := d.block
		switch b.Type {
		case "variable":
			v = m.variable(b, d)
		case "output":
			a := attributes(b.Body)
			if x := a["value"]; x != nil {
				v = m.eval(x.Expr, nil)
			} else {
				m.add("TFCK_REQUIRED", "error", "Missing output value", b.DefRange)
			}
			m.conditions(b.Body, "precondition", nil)
		default:
			v = m.instances(k, b)
		}
	}
	d.invalid = m.report.Errors > before
	d.val = v
	d.done = true
	d.active = false
	m.possible = prior
	m.current = prev
	m.address = address
	if m.Trace {
		node := m.node(m.prefix+k, v, d.pos, sorted(d.deps))
		if !node.Sensitive {
			node.Origin = d.origin
			if d.nonNull && !d.invalid {
				node.Nullability = "non_null"
			}
		}
		m.report.Nodes = append(m.report.Nodes, node)
	}
	return v
}
func (m *module) child(b *hcl.Block, attrs hcl.Attributes, args map[string]input) cty.Value {
	src := attrs["source"]
	dir := ""
	if src != nil {
		v, _ := src.Expr.Value(nil)
		if v.IsKnown() && !v.IsNull() && v.Type() == cty.String {
			path := v.AsString()
			if strings.HasPrefix(path, "./") || strings.HasPrefix(path, "../") {
				dir = filepath.Join(m.dir, path)
			} else {
				var manifest struct {
					Modules []struct{ Key, Dir, Source string }
				}
				var data []byte
				if root, err := os.OpenRoot(m.Root); err == nil {
					data, _ = root.ReadFile(".terraform/modules/modules.json")
					root.Close()
				}
				if json.Unmarshal(data, &manifest) == nil {
					for _, entry := range manifest.Modules {
						if entry.Key == strings.ReplaceAll(m.prefix, "module.", "")+b.Labels[0] && entry.Source == path {
							dir = entry.Dir
						}
					}
				}
			}
		}
	}
	if !filepath.IsLocal(dir) || !safeFile(filepath.ToSlash(dir)) || strings.Count(m.prefix, ".") > 64 {
		m.add("TFCK_MODULE", "deferred", "Module source is unavailable", b.DefRange)
		return cty.DynamicVal
	}
	for p := m; p != nil; p = p.parent {
		if p.dir == dir {
			m.add("TFCK_CYCLE", "error", "Recursive module", b.DefRange)
			return cty.DynamicVal
		}
	}
	root, _ := filepath.Abs(m.Root)
	if canonical, err := filepath.EvalSymlinks(root); err == nil {
		root = canonical
	}
	real, err := filepath.EvalSymlinks(filepath.Join(root, dir))
	if err != nil || real != filepath.Join(root, dir) {
		m.add("TFCK_MODULE", "deferred", "Module directory unavailable", b.DefRange)
		return cty.DynamicVal
	}
	child := m.newModule(m, dir, m.prefix+"module."+b.Labels[0]+".", args)
	if child.read() != nil {
		m.add("TFCK_MODULE", "deferred", "Cannot read module", b.DefRange)
		return cty.DynamicVal
	}
	return child.run()
}
