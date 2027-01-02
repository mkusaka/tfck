package analysis

import (
	"context"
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
	"github.com/mkusaka/tfck/internal/marks"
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
	optional     cty.Type // an input's declared type, including optional attributes
	exact        cty.Type // shape from syntax or a type constraint, independent of val
	eachType     cty.Type // shared by all instances of a for_each expansion
	invalid      bool
	deferred     bool
	virtual      bool // expansion has unknown cardinality
	block        *hcl.Block
	expr         hcl.Expression
	pos          hcl.Range
	active, done bool
	val          cty.Value
	deps         map[string]bool
}
type module struct {
	*session
	dir, prefix         string
	parent              *module
	base                *hcl.EvalContext
	items               map[string]*decl
	inputs              map[string]input
	caller              *decl
	rootCall            Location
	callScope           bindings
	virtual             int
	checking            bool
	checked             bool
	dormant             bool // The call has no instances, so its body is only validated.
	installed           bool
	children            []*module
	calls               map[string]*moduleCall
	current             *decl
	checks              []*hcl.Block
	outputs             []string
	pending             []string
	requiredProviders   map[string]string
	unknownRequirements bool
	providerVersions    map[string][]versionRequirement
	providerRemaps      map[string]string
	expectedAliases     []string // configuration_aliases of required_providers
	providerConfigs     hcl.Blocks
	stateBlocks         hcl.Blocks
	instancePath        stateAddress
	settings            map[string]hcl.Range
	testCases           []assumption
	hasBackend          bool
	constantLocals      map[string]bool
	prints              map[string]pureKey // By pure local; zero for others.
	payloads            map[string]bool    // Values that have marks about their elements.
	actionTriggers      []triggeredAction
	blockPath           string
	blockGates          []hcl.Expression
	importTargets       map[string]hcl.Range
	importIDs           map[[2]string]importedObject
	backend             *hcl.Block
}

func sorted[T any](m map[string]T) []string {
	if len(m) == 0 {
		return nil
	}
	keys := slices.AppendSeq(make([]string, 0, len(m)), maps.Keys(m))
	slices.Sort(keys)
	return keys
}

// withShared adds what modules called several times, and every case, share.
func (opt Options) withShared() Options {
	if opt.Cache == nil {
		opt.Cache = new(SyntaxCache)
	}
	if opt.Disk == nil {
		opt.Disk = new(Disk)
	}
	if opt.syntaxMemo == nil {
		opt.syntaxMemo = &opt.Disk.shared().facts
	}
	return opt
}

func Analyze(ctx context.Context, opt Options) (Report, error) {
	if opt.Root == "" {
		opt.Root = "."
	}
	if opt.Provider == nil {
		opt.Provider, _ = provider.Load("", "")
	}
	root, err := filepath.Abs(opt.Root)
	if err != nil {
		return Report{}, err
	}
	opt = opt.withShared()
	if canonical, err := opt.Disk.evalSymlinks(root); err == nil { // Once for all cases.
		root = canonical
	}
	s := &session{Options: opt, rootDir: root, ctx: ctx, sources: map[string][]byte{}, seen: map[string]bool{}, report: Report{Version: "1.0", Diagnostics: []Diagnostic{}}, budget: 50000}
	if opt.assume != nil {
		maps.Copy(s.sources, opt.assume.sources)
	}
	s.applyCatalogLock()
	m := s.newModule(nil, ".", "", map[string]input{})
	if err := m.read(); err != nil {
		return Report{}, err
	}
	if err := m.bindPlainProviders(); err != nil {
		return Report{}, err
	}
	if !opt.settled {
		m.assumeProviderVersions()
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
			if prior, replaced := m.inputs[k]; replaced && len(s.ignores) > 0 {
				s.incompleteIgnoreRange(prior.r)
			}
			m.inputs[k] = input{v, a.Expr.Range(), a.Expr}
		}
	}
	m.readEnvironment()
	m.run()
	m.reportStatic()
	if opt.assume != nil && opt.assume.test != nil {
		m.checkTestRun(opt.assume.test)
	}
	if opt.assume == nil || len(m.stateBlocksOf("import")) > 0 {
		m.checkMoves()
	}
	var pins map[string]string
	if data, err := s.readCatalogLock(); err == nil && data != nil {
		pins = s.catalogPins(data)
		if opt.Cases && !opt.FixSources {
			m.checkLockPlatforms(data)
		}
	}
	m.checkProviderVersions(pins)
	if opt.assume == nil {
		m.checkConventions()
	}
	if opt.Base != "" && opt.assume == nil {
		m.compareBase()
	}
	if opt.Cases && !opt.Concrete && opt.Query == "" {
		m.checkAssumptions()
	}
	if opt.Query != "" {
		e, ds := hclsyntax.ParseExpression([]byte(opt.Query), "<query>", hcl.InitialPos)
		s.syntaxDiags(ds)
		if !ds.HasErrors() {
			v := m.eval(e, nil)
			n := s.node("query", v, e.Range(), nil)
			n.Kind = "query"
			if !n.Sensitive && s.environment == nil && m.fact(e, nil).NonNull {
				n.Nullability = "non_null"
			}
			s.report.Answer = &n
		}
	}
	return s.finish(), ctx.Err()
}
func (s *session) newModule(parent *module, dir, prefix string, inputs map[string]input) *module {
	base := &hcl.EvalContext{Variables: map[string]cty.Value{
		"path": cty.ObjectVal(map[string]cty.Value{"root": cty.StringVal("."), "module": cty.StringVal(filepath.ToSlash(dir)), "cwd": cty.UnknownVal(cty.String)}),
		"terraform": cty.ObjectVal(map[string]cty.Value{
			"workspace": cty.UnknownVal(cty.String),
			"applying":  cty.UnknownVal(cty.Bool).RefineNotNull().Mark("ephemeral"),
		})}, Functions: builtin.ModuleScope(s.rootDir, dir, &s.Disk.functions)}
	return &module{session: s, dir: dir, prefix: prefix, parent: parent, base: base, inputs: inputs}
}
func (s *session) parse(name string, b []byte) parsed {
	name = filepath.ToSlash(name)
	s.readIgnores(name, b)
	s.sources[name] = b
	parse := func() (*hcl.File, hcl.Diagnostics) {
		if strings.HasSuffix(name, ".json") {
			f, ds := hjson.Parse(b, name)
			if f != nil && f.Body != nil && (strings.HasSuffix(name, ".tf.json") || strings.HasSuffix(name, ".tftest.json")) {
				f.Body = jsonBody{Body: f.Body} // Strings in variable files are no templates.
			}
			return f, ds
		}
		f, ds := hclsyntax.ParseConfig(b, name, hcl.InitialPos)
		if f != nil {
			simplifySyntax(f.Body.(*hclsyntax.Body))
		}
		return f, ds
	}
	entry := s.Cache.parse(name, b, func() (*hcl.File, hcl.Diagnostics) {
		if s.Disk == nil {
			return parse()
		}
		return s.Disk.parsed(name, b, parse)
	})
	s.syntaxDiags(entry.diagnostics)
	return entry
}

var top = hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{
	{Type: "variable", LabelNames: []string{"name"}}, {Type: "locals"}, {Type: "output", LabelNames: []string{"name"}},
	{Type: "resource", LabelNames: []string{"type", "name"}}, {Type: "data", LabelNames: []string{"type", "name"}},
	{Type: "ephemeral", LabelNames: []string{"type", "name"}}, {Type: "action", LabelNames: []string{"type", "name"}},
	{Type: "module", LabelNames: []string{"name"}}, {Type: "terraform"}, {Type: "provider", LabelNames: []string{"type"}},
	{Type: "check", LabelNames: []string{"name"}}, {Type: "moved"}, {Type: "import"}, {Type: "removed"},
}}

func (m *module) read() error {
	files := map[string][]byte{}
	entries, err := m.Disk.ReadDir(filepath.Join(m.rootDir, m.dir))
	if err != nil && (m.Files == nil || !errors.Is(err, os.ErrNotExist)) {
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
		name = filepath.FromSlash(name)
		if filepath.Dir(name) == m.dir && safeFile(filepath.ToSlash(name)) && configName(filepath.Base(name)) {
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
	var declarations, overrides hcl.Blocks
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
			b, err = m.Disk.ReadFile(filepath.Join(m.rootDir, name))
			if err != nil {
				return err
			}
		}
		entry := m.parse(name, b)
		f := entry.file
		if f == nil || f.Body == nil {
			continue
		}
		body, ds := m.contentOf(f.Body, &top)
		m.diags(ds)
		if body == nil {
			continue
		}
		if IsOverrideFile(name) {
			overrides = append(overrides, body.Blocks...)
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
	declarations, localOverrides, deferred := m.applyOverrides(declarations, overrides)
	m.items = make(map[string]*decl, count)
	m.pending = make([]string, 0, count-frozen)
	arena := make([]decl, 0, count-frozen)
	insert := func(key string, d decl) {
		arena = append(arena, d)
		m.insert(key, &arena[len(arena)-1])
	}
	seenChecks := map[string]hcl.Range{}
	var settings hcl.Blocks
	for _, b := range declarations {
		if err := m.ctx.Err(); err != nil {
			return err
		}
		if b == nil {
			continue
		}
		key := strings.Join(b.Labels, ".")
		if b.Type != "terraform" && !deferred[b] {
			m.declarationBody(b)
		}
		switch b.Type {
		case "locals":
			// Native syntax already separates attributes from blocks. Avoid a
			// map and an hcl.Attribute conversion per entry in a flat body.
			if native, ok := b.Body.(*hclsyntax.Body); ok && len(native.Blocks) == 0 && len(localOverrides) == 0 {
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
				for k, a := range m.languageAttributes(b.Body) {
					if override := localOverrides[k]; override != nil {
						if len(m.ignores) > 0 {
							m.incompleteIgnoreRange(a.Range)
						}
						a = override
					}
					insert("local."+k, decl{expr: a.Expr, pos: a.Expr.Range()})
				}
			}
			continue
		case "variable":
			key = "var." + key
		case "data", "ephemeral", "module", "output", "action":
			key = b.Type + "." + key
		case "resource":
		case "check":
			if !hclsyntax.ValidIdentifier(key) {
				m.add("TFCK_NAME", "error", "Invalid check name", b.DefRange)
			} else if prev, ok := seenChecks[key]; ok {
				m.add("TFCK_DUPLICATE", "error", "Duplicate check block", b.DefRange, prev)
			} else {
				seenChecks[key] = b.DefRange
				m.checks = append(m.checks, b)
			}
			continue
		case "terraform":
			if deferred[b] {
				m.unknownRequirements = true
			} else {
				settings = append(settings, b)
			}
			continue
		case "provider":
			if !deferred[b] {
				m.providerConfigs = append(m.providerConfigs, b)
			}
			continue
		case "moved", "removed", "import":
			m.stateBlocks = append(m.stateBlocks, b)
			continue
		}
		insert(key, decl{block: b, pos: b.DefRange, deferred: deferred[b]})
	}
	for _, b := range settings {
		content, _, _ := b.Body.PartialContent(languageBodies["terraform"])
		for _, setting := range content.Blocks {
			switch setting.Type {
			case "backend":
				m.backend, m.hasBackend = setting, true
			case "cloud", "state_store":
				m.hasBackend = true
			}
		}
		m.declarationBody(b)
		m.readProviderRequirements(b.Body)
	}
	local := true
	for p := m; p != nil; p = p.parent {
		local = local && !p.installed
	}
	if local {
		if m.report.LocalDirs == nil {
			m.report.LocalDirs = make(map[string]bool)
		}
		m.report.LocalDirs[m.dir] = true
		m.reportUnused()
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
	if d.block != nil && d.block.Type == "output" {
		m.outputs = append(m.outputs, k)
	}
	if !d.done {
		m.pending = append(m.pending, k)
	}
}
func (m *module) run() {
	if m.checked || m.checking {
		return
	}
	m.checking = true
	if m.dormant {
		validating, trace, budget := m.validating, m.Trace, m.budget
		m.validating, m.Trace = true, false
		defer func() { m.validating, m.Trace, m.budget = validating, trace, budget }()
	}
	prior, address := m.possible, m.address
	m.possible = m.virtual
	if !filepath.IsLocal(m.dir) {
		m.address = strings.TrimSuffix(m.prefix, ".")
	}
	defer func() {
		m.possible, m.address = prior, address
		m.checking, m.checked = false, true
	}()
	slices.Sort(m.pending)
	for _, k := range m.pending {
		if m.ctx.Err() != nil {
			return
		}
		if m.parent == nil && m.assume != nil && m.assume.unaffected[k] {
			continue
		}
		m.resolve(k)
	}
	for _, k := range sorted(m.inputs) {
		if m.items["var."+k] == nil {
			level := "warning"
			if m.parent != nil {
				if m.unknownModuleArgument(k) {
					continue
				}
				level = "error"
				m.argument(k)
			}
			m.add("TFCK_INPUT", level, "Undeclared module input", m.inputs[k].r)
		}
	}
	m.checkActionInstances()
	m.checkScopedBlocks()
	m.duplicateProviders()
	if m.assume == nil {
		m.checkProviderAliases()
		if !m.dormant {
			m.checkSpelling()
		}
	}
	for _, child := range m.children {
		child.run()
	}
	for _, name := range sorted(m.calls) {
		k := "module." + name
		d, call := m.items[k], m.calls[name]
		if len(call.unavailable) > 0 {
			// Check caller expressions even when no child declarations were loaded.
			prev, address, prior := m.current, m.address, m.possible
			m.current, m.address, m.possible = d, m.prefix+k, m.virtual
			if d.virtual {
				m.possible++
			}
			attrs := call.attrs
			for _, name := range sorted(attrs) {
				if moduleArgument(name) {
					for _, scope := range call.unavailable {
						m.eval(attrs[name].Expr, scope)
					}
				}
			}
			m.current, m.address, m.possible = prev, address, prior
		}
		if m.Trace && d.done {
			m.traceDecl(k, d)
		}
	}
}
func (m *module) resolve(k string) cty.Value {
	d := m.items[k]
	if d == nil || d.deferred {
		return cty.DynamicVal
	}
	if m.Trace && m.current != nil && m.current != d {
		m.current.deps[m.prefix+k] = true
	}
	if d.done {
		return d.val
	}
	if d.active {
		m.cycle(k, d)
		return cty.DynamicVal
	}
	if d.block != nil && d.block.Type == "module" {
		return m.moduleValue(k, d, nil, nil)
	}
	if m.Disk.Costs != nil {
		defer m.measure(k, d)()
	}
	address := m.address
	m.address = m.prefix + k
	prev := m.current
	m.current = d
	prior := m.possible
	m.possible = m.virtual
	d.active = true
	validating, expanding := m.validating, m.expanding
	m.validating, m.expanding = m.dormant, false
	before := m.report.Errors
	var v cty.Value
	if d.expr != nil {
		v = m.pureLocal(k, d)
	} else {
		b := d.block
		switch b.Type {
		case "variable":
			v = m.variable(b, d)
		case "output":
			v = m.outputValue(b, d)
		default:
			v = m.instances(k, b)
			if m.Assumed[k] && m.parent == nil {
				v = cty.DynamicVal
				if attrs := m.attributesOf(b.Body); attrs["count"] == nil && attrs["for_each"] == nil {
					v = cty.UnknownVal(m.Provider.Type(m.resourceSchema(b, attrs)))
				}
			}
			if b.Type == "ephemeral" && d.virtual {
				v = v.Mark("ephemeral")
			}
		}
	}
	d.invalid = m.report.Errors > before
	d.val = v
	d.done = true
	d.active = false
	m.validating, m.expanding = validating, expanding
	m.possible = prior
	m.current = prev
	m.address = address
	if m.Trace {
		m.traceDecl(k, d)
	}
	return v
}

func (m *module) cycle(k string, d *decl) {
	address, prior := m.address, m.possible
	m.address, m.possible = m.prefix+k, m.virtual
	m.add("TFCK_CYCLE", "error", "Cyclic dependency", d.pos)
	m.address, m.possible = address, prior
}

func (m *module) traceDecl(k string, d *decl) {
	node := m.node(m.prefix+k, d.val, d.pos, sorted(d.deps))
	if !node.Sensitive && m.environment == nil {
		node.Origin = d.origin
		if d.nonNull && !d.invalid {
			node.Nullability = "non_null"
		}
	}
	m.report.Nodes = append(m.report.Nodes, node)
}

func (m *module) loadChild(b *hcl.Block, attrs hcl.Attributes, args map[string]input) *module {
	src := attrs["source"]
	dir := ""
	installed := m.installed
	root := m.rootDir
	if src != nil {
		v, ds := src.Expr.Value(nil)
		if !ds.HasErrors() && v.IsKnown() && !v.IsNull() && v.Type() == cty.String {
			path := v.AsString()
			if strings.HasPrefix(path, "./") || strings.HasPrefix(path, "../") {
				if portablePath(path) {
					dir, _ = filepath.Rel(root, filepath.Join(root, m.dir, path))
				}
			} else {
				installed = true
				dir = m.installedDir(strings.ReplaceAll(m.prefix, "module.", "")+b.Labels[0], path, attrs["version"])
			}
		}
	}
	// A parent directory like ../.. becomes a valid filename once a leaf is added.
	outside := !filepath.IsLocal(dir)
	if dir == "" || (outside && installed) || !safeFile(filepath.ToSlash(filepath.Join(dir, "main.tf"))) || strings.Count(m.prefix, ".") > 64 {
		m.add("TFCK_MODULE", "deferred", "Module source is unavailable. Run tfck init to install it.", b.DefRange)
		return nil
	}
	for p := m; p != nil; p = p.parent {
		if p.dir == dir {
			m.add("TFCK_CYCLE", "error", "Recursive module", b.DefRange)
			return nil
		}
	}
	real, err := m.Disk.evalSymlinks(filepath.Join(root, dir))
	if err != nil && errors.Is(err, os.ErrNotExist) && m.hasVirtualDir(root, dir) {
		real = filepath.Join(root, dir)
		err = nil
	}
	if !installed && errors.Is(err, os.ErrNotExist) && !m.overlaid(root, dir) {
		m.addDetails(provider.Details{Suggestion: m.nearbyDir(root, dir)}, "TFCK_MODULE", "error", "The directory of this module does not exist", src.Expr.Range())
		return nil
	}
	if err != nil || real != filepath.Join(root, dir) {
		m.add("TFCK_MODULE", "deferred", "Module directory unavailable", b.DefRange)
		return nil
	}
	child := m.newModule(m, dir, m.prefix+"module."+b.Labels[0]+".", args)
	child.installed = installed || inInstalledModule(filepath.ToSlash(dir)+"/")
	child.rootCall = m.rootCall
	if m.parent == nil {
		child.rootCall = m.loc(b.DefRange)
	}
	if outside {
		if m.moduleCalls == nil {
			m.moduleCalls = make(map[string]moduleCallSite)
		}
		m.moduleCalls[strings.TrimSuffix(child.prefix, ".")] = moduleCallSite{filepath.ToSlash(dir), child.rootCall}
	}
	child.providerRemaps = m.remapProviders(attrs["providers"])
	if child.read() != nil {
		m.add("TFCK_MODULE", "deferred", "Cannot read module", b.DefRange)
		return nil
	}
	return child
}

// overlaid reports whether an editor has files in a directory.
func (m *module) overlaid(root, dir string) bool {
	for name := range m.Files {
		if filepath.Join(root, filepath.Dir(filepath.FromSlash(name))) == filepath.Join(root, dir) {
			return true
		}
	}
	return false
}

// nearbyDir suggests a source for a missing directory from its siblings.
func (m *module) nearbyDir(root, dir string) string {
	entries, _ := m.Disk.ReadDir(filepath.Join(root, filepath.Dir(dir)))
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	name := closestName(filepath.Base(dir), names)
	if name == "" {
		return ""
	}
	rel, err := filepath.Rel(m.dir, filepath.Join(filepath.Dir(dir), name))
	if err != nil {
		return ""
	}
	if rel = filepath.ToSlash(rel); !strings.HasPrefix(rel, "../") {
		rel = "./" + rel
	}
	return rel
}

func (m *module) child(b *hcl.Block, attrs hcl.Attributes, scope bindings) *module {
	args := map[string]input{}
	for k, a := range attrs {
		if moduleArgument(k) {
			args[k] = input{cty.NilVal, a.Expr.Range(), a.Expr}
		}
	}
	child := m.loadChild(b, attrs, args)
	if child != nil {
		child.caller, child.callScope, child.virtual = m.current, scope, m.possible
		child.dormant = m.dormant
	}
	return child
}

// The shape contains instance ordinals, not output values. Keep the expansion
// active only while resolving dependencies shared by the entire call.
type moduleCall struct {
	shape       cty.Value
	attrs       hcl.Attributes
	instances   []*module
	unavailable []bindings
	full        bool
	projected   hcl.Expression
	projection  cty.Value
}

func moduleArgument(name string) bool {
	switch name {
	case "source", "version", "providers", "for_each", "count", "depends_on":
		return false
	}
	return true
}

func (m *module) moduleValue(k string, d *decl, paths []hcl.Traversal, expr hcl.Expression) cty.Value {
	if d.deferred {
		return cty.DynamicVal
	}
	if m.Trace && m.current != nil && m.current != d {
		m.current.deps[m.prefix+k] = true
	}
	full := len(paths) == 0
	for _, p := range paths {
		full = full || len(p) == 0
	}
	if d.done && (full || !d.virtual || !d.val.IsMarked()) {
		return d.val
	}
	if d.active {
		m.cycle(k, d)
		return cty.DynamicVal
	}
	name := d.block.Labels[0]
	call := m.calls[name]
	if call == nil {
		call = &moduleCall{}
		if m.calls == nil {
			m.calls = map[string]*moduleCall{}
		}
		m.calls[name] = call
		prev, address, prior := m.current, m.address, m.possible
		m.current, m.address, m.possible = d, m.prefix+k, m.virtual
		d.active = true
		before := m.report.Errors
		call.shape = m.instances(k, d.block)
		d.invalid = m.report.Errors > before
		d.active = false
		m.current, m.address, m.possible = prev, address, prior
	}
	if full {
		if call.full {
			m.cycle(k, d)
			return cty.DynamicVal
		}
		call.full = true
	} else if expr == call.projected {
		return call.projection
	}
	// Each instance can use the same feedback expression over the same shape.
	// Keep one projection, not one padded collection per reference.
	reusable := !full && len(call.instances) > 1
	shape, shapeMarks := call.shape.Unmark()
	project := func(slot, key cty.Value) cty.Value {
		if slot.Type() != cty.Number || m.ctx.Err() != nil {
			return cty.DynamicVal
		}
		i, _ := slot.AsBigFloat().Int64()
		child := call.instances[i]
		out := bindings{}
		missing := false
		field := func(name string) {
			if output := "output." + name; child.items[output] != nil {
				if _, ok := out[name]; !ok {
					out[name] = child.resolve(output)
					reusable = reusable && child.items[output].done
				}
			} else {
				missing = true
			}
		}
		all := full
		for _, path := range paths {
			if all {
				break
			}
			if key != cty.NilVal {
				index := cty.NilVal
				switch x := path[0].(type) {
				case hcl.TraverseIndex:
					index = x.Key
				case hcl.TraverseAttr:
					if !shape.Type().IsObjectType() && !shape.Type().IsMapType() {
						continue
					}
					index = cty.StringVal(x.Name)
				}
				if key != cty.DynamicVal && index != cty.NilVal && index != cty.DynamicVal {
					v, ds := hcl.Index(shape, index, nil)
					if ds.HasErrors() || !v.RawEquals(slot) {
						continue
					}
				}
				path = path[1:]
			} else if autoSplat(path[0]) {
				path = path[1:]
			}
			if len(path) == 0 {
				all = true
			} else {
				field(traversalName(path[0]))
			}
		}
		if all || missing {
			for _, k := range child.outputs {
				name := strings.TrimPrefix(k, "output.")
				if all {
					field(name)
				} else if _, ok := out[name]; !ok {
					out[name] = cty.DynamicVal // Retain names for missing-output diagnostics.
				}
			}
		}
		return cty.ObjectVal(out)
	}
	v := cty.DynamicVal
	switch t := shape.Type(); {
	case t == cty.Number:
		v = project(shape, cty.NilVal)
	case t.IsListType(), t.IsMapType():
		sample := cty.DynamicVal
		if len(call.instances) > 0 {
			sample = project(cty.Zero, cty.DynamicVal)
		}
		if t.IsListType() {
			v = cty.UnknownVal(cty.List(sample.Type())).Refine().CollectionLengthLowerBound(shape.Range().LengthLowerBound()).NewValue()
		} else {
			v = cty.UnknownVal(cty.Map(sample.Type()))
		}
		v = marks.WithElement(v, sample)
	case t.IsTupleType():
		out := make([]cty.Value, 0, shape.LengthInt())
		for it := shape.ElementIterator(); it.Next(); {
			key, slot := it.Element()
			out = append(out, project(slot, key))
		}
		v = cty.TupleVal(out)
	case t.IsObjectType():
		out := bindings{}
		for it := shape.ElementIterator(); it.Next(); {
			key, slot := it.Element()
			out[key.AsString()] = project(slot, key)
		}
		v = cty.ObjectVal(out)
	}
	v = v.WithMarks(shapeMarks)
	if full {
		d.val, d.done, call.full = v, true, false
		if child := call.singleChild(); child != nil {
			types := make(map[string]cty.Type, len(child.outputs))
			for _, k := range child.outputs {
				out := child.items[k]
				t := cty.DynamicPseudoType
				if out.done && !out.invalid && !out.val.ContainsMarked() && out.exact != cty.NilType {
					t = out.exact
				}
				types[strings.TrimPrefix(k, "output.")] = t
			}
			d.exact = cty.Object(types)
		}
	} else if reusable && m.ctx.Err() == nil {
		call.projected, call.projection = expr, v
	}
	return v
}

func (call *moduleCall) singleChild() *module {
	if call != nil && call.shape.Type() == cty.Number {
		return call.instances[0]
	}
	return nil
}

func (m *module) dependsOn(attrs hcl.Attributes) {
	if a := attrs["depends_on"]; a != nil {
		items, ds := hcl.ExprList(a.Expr)
		if ds.HasErrors() {
			m.add("TFCK_META", "error", "depends_on requires a static list of references", a.Expr.Range())
			return
		}
		for _, e := range items {
			tr, ds := staticTraversal(e)
			if ds.HasErrors() {
				m.add("TFCK_META", "error", "depends_on requires a static reference", e.Range())
				continue
			}
			k := referenceKey(tr)
			end := 2
			if address, n := resourceReference(tr); address != "" {
				k, end = address, n
			}
			root := tr.RootName()
			if root == "path" {
				m.checkBuiltins([]hcl.Traversal{tr}, nil)
			}
			if root == "each" || root == "count" {
				m.add("TFCK_META", "error", root+" is not available in depends_on", e.Range())
				continue
			}
			if len(tr) < 2 && root != "self" || (root == "resource" || root == "data" || root == "ephemeral") && len(tr) < 3 {
				m.add("TFCK_META", "error", "depends_on requires an object reference", e.Range())
				continue
			}
			if root == "ephemeral" {
				end = 3
			}
			if len(tr) > end {
				if _, index := tr[end].(hcl.TraverseIndex); index && (end > 2 || tr.RootName() != "var" && tr.RootName() != "local") {
					end++
				}
				if len(tr) > end && tr.RootName() == "module" {
					end++ // Terraform permits a module output as a dependency.
				}
			}
			if len(tr) > end {
				m.add("TFCK_META", "error", "depends_on must reference a whole object, not one of its attributes", e.Range())
				continue
			}
			if k == "" {
				continue
			}
			d := m.items[k]
			if d == nil {
				m.undeclared(k, e.Range())
				continue
			}
			m.resolve(k)
			if d.block != nil && d.block.Type == "module" && !d.active && !d.deferred {
				for _, child := range m.calls[d.block.Labels[0]].instances {
					if child.checking {
						m.cycle(k, d)
						break
					}
					child.run()
				}
			}
		}
	}
}

func (m *module) argument(name string) (input, bool) {
	in, ok := m.inputs[name]
	if ok && in.v == cty.NilVal {
		p := m.parent
		prev, address := p.current, m.address
		p.current, m.address = m.caller, strings.TrimSuffix(m.prefix, ".")
		in.v = p.eval(in.expr, m.callScope)
		p.current, m.address = prev, address
		m.inputs[name] = in
	}
	return in, ok
}
