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
	exact        cty.Type // shape from syntax or a type constraint, independent of val
	eachType     cty.Type // shared by all instances of a for_each expansion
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
	children    map[string]*module
	current     *decl
	checks      []*hcl.Block
	providers   map[string]bool
	pending     []string
}

func sorted[T any](m map[string]T) []string {
	if len(m) == 0 {
		return nil
	}
	keys := slices.AppendSeq(make([]string, 0, len(m)), maps.Keys(m))
	slices.Sort(keys)
	return keys
}
func Analyze(ctx context.Context, opt Options) (Report, error) {
	if opt.Root == "" {
		opt.Root = "."
	}
	if opt.Provider == nil {
		opt.Provider, _ = provider.Load("", "")
	}
	s := &session{Options: opt, ctx: ctx, sources: map[string][]byte{}, seen: map[string]bool{}, report: Report{Version: "1.0", Diagnostics: []Diagnostic{}}, budget: 50000}
	s.applyCatalogLock()
	m := s.newModule(nil, ".", "", map[string]input{})
	if err := m.read(); err != nil {
		return Report{}, err
	}
	for _, path := range opt.inputPaths() {
		if err := ctx.Err(); err != nil {
			return Report{}, err
		}
		b, err := opt.inputBytes(path)
		if err != nil {
			return Report{}, errors.New("cannot read variable file")
		}
		f := s.parse(filepath.Base(path), b).file
		if f == nil || f.Body == nil {
			continue
		}
		attrs, ds := f.Body.JustAttributes()
		s.diags(ds)
		for k, a := range attrs {
			m.checkObjectKeys(a.Expr, nil)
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
		"terraform": cty.ObjectVal(map[string]cty.Value{"workspace": cty.UnknownVal(cty.String)})}, Functions: builtin.Scope(s.Root)}
	return &module{session: s, dir: dir, prefix: prefix, parent: parent, base: base, inputs: inputs}
}
func (s *session) parse(name string, b []byte) parsed {
	name = filepath.ToSlash(name)
	s.sources[name] = b
	entry := s.Cache.parse(name, b, func() (*hcl.File, hcl.Diagnostics) {
		if strings.HasSuffix(name, ".json") {
			return hjson.Parse(b, name)
		}
		return hclsyntax.ParseConfig(b, name, hcl.InitialPos)
	})
	s.diags(entry.diagnostics)
	return entry
}

var top = hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{
	{Type: "variable", LabelNames: []string{"name"}}, {Type: "locals"}, {Type: "output", LabelNames: []string{"name"}},
	{Type: "resource", LabelNames: []string{"type", "name"}}, {Type: "data", LabelNames: []string{"type", "name"}},
	{Type: "ephemeral", LabelNames: []string{"type", "name"}},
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
		if !e.Type().IsRegular() || !configName(name) {
			continue
		}
		files[filepath.Join(m.dir, name)] = nil
	}
	for name, b := range m.Files {
		if filepath.Dir(name) == m.dir && filepath.IsLocal(name) && configName(filepath.Base(name)) {
			if b == nil {
				delete(files, name)
				continue
			}
			files[name] = b
		}
	}
	// Pre-size the symbol table after decoding the headers. Keep one
	// per-module allocation for mutable declarations, independent of the
	// editor syntax cache shared by snapshots.
	var declarations hcl.Blocks
	var literals map[*hclsyntax.Body][]literalBinding
	frozen := 0
	count := 0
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
		entry := m.parse(name, b)
		f := entry.file
		if f == nil || f.Body == nil {
			continue
		}
		body, ds := f.Body.Content(&top)
		m.diags(ds)
		if body == nil {
			continue
		}
		if !m.Trace && len(entry.literals) > 0 {
			if literals == nil {
				literals = map[*hclsyntax.Body][]literalBinding{}
			}
			maps.Copy(literals, entry.literals)
		}
		declarations = append(declarations, body.Blocks...)
		for _, b := range body.Blocks {
			if native, ok := b.Body.(*hclsyntax.Body); ok && b.Type == "locals" {
				count += len(native.Attributes)
				frozen += len(literals[native])
			} else {
				count++
			}
		}
	}
	m.items = make(map[string]*decl, count)
	m.pending = make([]string, 0, count-frozen)
	arena := make([]decl, 0, count-frozen)
	insert := func(key string, d decl) {
		arena = append(arena, d)
		m.insert(key, &arena[len(arena)-1])
	}
	for _, b := range declarations {
		if err := m.ctx.Err(); err != nil {
			return err
		}
		key := strings.Join(b.Labels, ".")
		switch b.Type {
		case "locals":
			// Native syntax already separates attributes from blocks. Avoid a
			// map and an hcl.Attribute conversion per entry in a flat body.
			if native, ok := b.Body.(*hclsyntax.Body); ok && len(native.Blocks) == 0 {
				known := literals[native]
				for i := range known {
					binding := &known[i]
					m.insert(binding.key, &binding.value)
				}
				if len(known) == len(native.Attributes) {
					continue
				}
				for k, a := range native.Attributes {
					if len(known) > 0 && literal(a.Expr) != nil {
						continue
					}
					insert("local."+k, decl{expr: a.Expr, pos: a.Expr.Range()})
				}
			} else {
				attrs, ds := b.Body.JustAttributes()
				m.diags(ds)
				for k, a := range attrs {
					insert("local."+k, decl{expr: a.Expr, pos: a.Expr.Range()})
				}
			}
			continue
		case "variable":
			key = "var." + key
		case "data", "ephemeral", "module", "output":
			key = b.Type + "." + key
		case "resource":
		case "check":
			m.checks = append(m.checks, b)
			continue
		case "terraform":
			for _, required := range blocks(b.Body, "required_providers") {
				if m.providers == nil {
					m.providers = map[string]bool{}
				}
				for name := range attributes(required.Body) {
					m.providers[name] = true
				}
			}
			continue
		default:
			m.add("TFCK_SCOPE", "deferred", "Block validation unavailable", b.DefRange)
			continue
		}
		insert(key, decl{block: b, pos: b.DefRange})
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
	if !d.done {
		m.pending = append(m.pending, k)
	}
}
func (m *module) run() cty.Value {
	out := map[string]cty.Value{}
	slices.Sort(m.pending)
	for _, k := range m.pending {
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
		body, _, ds := b.Body.PartialContent(&hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{{Type: "data", LabelNames: []string{"type", "name"}}}})
		m.diags(ds)
		scope := bindings{}
		if body != nil {
			for _, data := range body.Blocks {
				m.checkStaticReferences(attributes(data.Body), nil)
				m.checkNestedReferences(data.Body, nil)
				m.add("TFCK_SCOPE", "deferred", "Check data source validation unavailable", data.DefRange)
				scope["data."+strings.Join(data.Labels, ".")] = cty.DynamicVal
			}
		}
		m.conditions(b.Body, "assert", scope)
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
		d.exact = m.exactType(d.expr, nil, 0)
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
		case "ephemeral":
			v = m.instances(k, b).Mark("ephemeral")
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
	if err != nil && errors.Is(err, os.ErrNotExist) && m.hasVirtualDir(root, dir) {
		real = filepath.Join(root, dir)
		err = nil
	}
	if err != nil || real != filepath.Join(root, dir) {
		m.add("TFCK_MODULE", "deferred", "Module directory unavailable", b.DefRange)
		return cty.DynamicVal
	}
	child := m.newModule(m, dir, m.prefix+"module."+b.Labels[0]+".", args)
	if child.read() != nil {
		m.add("TFCK_MODULE", "deferred", "Cannot read module", b.DefRange)
		return cty.DynamicVal
	}
	single := attrs["count"] == nil && attrs["for_each"] == nil
	if single {
		if m.children == nil {
			m.children = map[string]*module{}
		}
		m.children[b.Labels[0]] = child
	}
	out := child.run()
	if single && out.Type().IsObjectType() {
		types := make(map[string]cty.Type)
		for name := range out.Type().AttributeTypes() {
			if a := attributes(child.items["output."+name].block.Body)["value"]; a != nil {
				types[name] = child.exactType(a.Expr, nil, 0)
			}
		}
		m.current.exact = cty.Object(types)
	}
	return out
}
