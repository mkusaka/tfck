package analysis

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/builtin"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

var (
	testFileBody  = languageSchema("", "test variables variable:name provider:name mock_provider:name run:name override_resource override_data override_module override_ephemeral")
	testRunBody   = languageSchema("command providers expect_failures state_key parallel skip_cleanup", "variables plan_options assert module backend:type override_resource override_data override_module override_ephemeral")
	testModule    = languageSchema("source! version", "")
	testPlan      = languageSchema("mode refresh replace target", "")
	testOverrides = map[string]string{"override_resource": "", "override_data": "data.", "override_module": "module."}
)

// testRun is one run block of a test file, analyzed as a case of the module
// that it selects.
type testRun struct {
	name     string
	file     string
	block    *hcl.Block
	content  *hcl.BodyContent
	names    map[string]bool // runs that can be read, and whether they run the root module
	extra    bindings        // supplied variables, as var.NAME
	replaced bool            // outputs of a child module are overridden
	root     string          // directory of an alternative module
	after    bool            // an earlier run may have left a state
}

func testFileName(name string) bool {
	return !strings.HasPrefix(name, ".") && (strings.HasSuffix(name, ".tftest.hcl") || strings.HasSuffix(name, ".tftest.json"))
}

// ownFiles visits files in the root and, up to two levels below it, in
// directories without configuration of their own.
func (m *module) ownFiles(visit func(dir string, depth int, entry os.DirEntry)) {
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		entries, err := m.readDir(dir)
		if err != nil || depth > 0 && slices.ContainsFunc(entries, func(e os.DirEntry) bool { return configName(e.Name()) }) {
			return
		}
		for _, e := range entries {
			switch {
			case strings.HasPrefix(e.Name(), "."):
			case e.IsDir() && depth < 2:
				walk(filepath.Join(dir, e.Name()), depth+1)
			case e.Type().IsRegular():
				visit(dir, depth, e)
			}
		}
	}
	walk("", 0)
}

// testAssumptions also reads tests, the default test directory, when it has
// configuration of its own. Its files then test the parent module.
func (m *module) testAssumptions(automatic map[string]input) []assumption {
	configured := func(dir string) bool {
		entries, _ := m.readDir(dir)
		return slices.ContainsFunc(entries, func(e os.DirEntry) bool { return configName(e.Name()) })
	}
	if filepath.Base(m.rootDir) == "tests" && configured("..") {
		return nil
	}
	var out []assumption
	visit := func(dir string, _ int, entry os.DirEntry) {
		if !testFileName(entry.Name()) || m.ctx.Err() != nil {
			return
		}
		name := filepath.ToSlash(filepath.Join(dir, entry.Name()))
		src, err := m.source(name)
		if err != nil {
			return
		}
		if f := m.parse(name, src).file; f != nil && f.Body != nil {
			out = append(out, m.testRuns(name, src, f.Body, automatic)...)
		}
	}
	m.ownFiles(visit)
	if configured("tests") {
		entries, _ := m.readDir("tests")
		for _, entry := range entries {
			visit("tests", 1, entry)
		}
	}
	return out
}

func (m *module) testRuns(name string, src []byte, body hcl.Body, automatic map[string]input) []assumption {
	content := m.languageBody(body, testFileBody)
	names := map[string]bool{}
	first := map[string]hcl.Range{}
	base := maps.Clone(automatic)
	replaced := false
	for _, b := range content.Blocks {
		switch b.Type {
		case "run":
			if prev, ok := first[b.Labels[0]]; ok {
				m.add("TFCK_DUPLICATE", "error", "Duplicate run block", b.DefRange, prev)
			} else {
				first[b.Labels[0]] = b.DefRange
				names[b.Labels[0]] = len(m.blocksOf(b.Body, "module")) == 0
			}
		case "override_module":
			replaced = true
		}
	}
	for _, b := range content.Blocks {
		if b.Type == "variables" {
			m.testVariables(b, names, base, base)
		}
	}
	var out []assumption
	applied := false
	earlier := m.runOrder(content.Blocks, first)
	for _, b := range content.Blocks {
		if b.Type != "run" || first[b.Labels[0]] != b.DefRange {
			continue
		}
		run := &testRun{name: b.Labels[0], file: name, block: b, names: map[string]bool{}, replaced: replaced, after: applied, content: m.languageBody(b.Body, testRunBody), extra: bindings{}}
		for _, other := range earlier(run.name) {
			run.names[other] = names[other]
		}
		if a := run.content.Attributes["command"]; a != nil {
			if word := hcl.ExprAsKeyword(a.Expr); word != "plan" && word != "apply" {
				m.addDetails(provider.Details{Expected: "plan or apply"}, "TFCK_TEST", "error", "Invalid run command", a.Expr.Range())
			}
		}
		if a := run.content.Attributes["command"]; a == nil || hcl.ExprAsKeyword(a.Expr) != "plan" {
			applied = true
		}
		values := maps.Clone(base)
		local := true
		for _, child := range run.content.Blocks {
			switch child.Type {
			case "variables":
				m.testVariables(child, run.names, base, values)
			case "assert":
				m.conditionSyntax(child, b)
			case "plan_options":
				// Targets leave out other resources and their conditions.
				run.replaced = run.replaced || m.languageBody(child.Body, testPlan).Attributes["target"] != nil
			case "override_module":
				run.replaced = true
			case "module":
				run.root, local = m.testModuleRoot(child)
			}
		}
		if !local {
			continue // An installed module; its declarations are not known here.
		}
		for key, in := range values {
			run.extra["var."+key] = in.v
		}
		out = append(out, assumption{label: "run \"" + run.name + "\" in " + name + " executes", values: values, supplied: true, sources: map[string][]byte{name: src}, test: run})
	}
	return out
}

// runOrder tells which runs a run can read. Each waits for the ones above it,
// unless both are parallel and have states of their own, and for those that it
// reads. So a later run is out of reach if it waits for this one.
func (m *module) runOrder(blocks hcl.Blocks, first map[string]hcl.Range) func(string) []string {
	type order struct {
		name, state string
		parallel    bool
		reads       map[string]bool
	}
	var runs []order
	// Something else than a literal may be parallel.
	parallel := func(body hcl.Body, otherwise bool) bool {
		if a := attributes(body)["parallel"]; a != nil {
			return hcl.ExprAsKeyword(a.Expr) != "false"
		}
		return otherwise
	}
	text := func(a *hcl.Attribute) string {
		if v, ds := a.Expr.Value(nil); !ds.HasErrors() && v.Type() == cty.String && v.IsKnown() && !v.IsNull() {
			return v.AsString()
		}
		return fmt.Sprint("unknown ", len(runs))
	}
	all := false
	for _, b := range blocks {
		if b.Type == "test" {
			all = parallel(b.Body, all)
		}
	}
	for _, b := range blocks {
		if b.Type != "run" || first[b.Labels[0]] != b.DefRange {
			continue
		}
		run := order{name: b.Labels[0], parallel: parallel(b.Body, all), reads: map[string]bool{}}
		for _, child := range m.blocksOf(b.Body, "module") {
			if a := attributes(child.Body)["source"]; a != nil {
				run.state = text(a)
			}
		}
		if a := attributes(b.Body)["state_key"]; a != nil {
			run.state = text(a)
		}
		for _, kind := range []string{"variables", "assert"} {
			for _, child := range m.blocksOf(b.Body, kind) {
				for _, a := range attributes(child.Body) {
					for _, tr := range a.Expr.Variables() {
						if tr.RootName() == "run" && len(tr) > 1 {
							run.reads[traversalName(tr[1])] = true
						}
					}
				}
			}
		}
		runs = append(runs, run)
	}
	waits := func(j, i int) bool {
		a, b := runs[i], runs[j]
		return b.reads[a.name] || i < j && (!a.parallel || !b.parallel || a.state == b.state)
	}
	return func(name string) (out []string) {
		at := slices.IndexFunc(runs, func(r order) bool { return r.name == name })
		behind := map[int]bool{at: true}
		for next := []int{at}; len(next) > 0; next = next[1:] {
			for j := range runs {
				if !behind[j] && waits(j, next[0]) {
					behind[j] = true
					next = append(next, j)
				}
			}
		}
		for i, r := range runs {
			if i < at || !behind[i] {
				out = append(out, r.name)
			}
		}
		return out
	}
}

func (m *module) testModuleRoot(b *hcl.Block) (string, bool) {
	a := m.languageBody(b.Body, testModule).Attributes["source"]
	if a == nil {
		return "", false
	}
	v, ds := a.Expr.Value(nil)
	if ds.HasErrors() || v.Type() != cty.String || !v.IsKnown() || v.IsNull() || !strings.HasPrefix(v.AsString(), "./") && !strings.HasPrefix(v.AsString(), "../") {
		return "", false
	}
	dir := filepath.Join(m.rootDir, filepath.FromSlash(v.AsString()))
	entries, err := m.Disk.ReadDir(dir)
	if os.IsNotExist(err) {
		m.add("TFCK_MODULE", "error", "Module directory does not exist", a.Expr.Range())
	}
	return dir, err == nil && slices.ContainsFunc(entries, func(e os.DirEntry) bool { return configName(e.Name()) })
}

// testVariables adds the values of a variables block to values. Values that
// depend on other runs or variables stay unknown.
func (m *module) testVariables(b *hcl.Block, runs map[string]bool, shared, values map[string]input) {
	for name, a := range m.languageAttributes(b.Body) {
		for _, tr := range a.Expr.Variables() {
			key := referenceKey(tr)
			variable, isVar := strings.CutPrefix(key, "var.")
			if _, supplied := shared[variable]; isVar && !supplied && m.items[key] == nil {
				m.undeclared(key, tr.SourceRange())
			}
			m.testRunReference(tr, runs)
		}
		ctx := m.base.NewChild()
		ctx.Variables = map[string]cty.Value{"var": cty.DynamicVal, "run": cty.DynamicVal}
		v, ds := a.Expr.Value(ctx)
		if ds.HasErrors() {
			v = cty.DynamicVal
			if !m.syntaxOf(a.Expr).providerCalls {
				m.diags(ds)
			}
		}
		values[name] = input{v: v, r: a.Expr.Range(), expr: a.Expr}
	}
}

func (m *module) testRunReference(tr hcl.Traversal, runs map[string]bool) {
	if tr.RootName() != "run" || len(tr) < 2 {
		return
	}
	name := traversalName(tr[1])
	ofRoot, declared := runs[name]
	if name != "" && !declared {
		m.addDetails(provider.Details{Suggestion: closestName(name, sorted(runs))}, "TFCK_REFERENCE", "error", "No earlier run block has this name", tr.SourceRange())
	}
	if ofRoot && len(tr) > 2 && (m.assume == nil || m.assume.test.root == "") {
		if output := traversalName(tr[2]); output != "" && m.items["output."+output] == nil {
			m.undeclared("output."+output, tr.SourceRange())
		}
	}
}

func closestName(name string, candidates []string) string {
	match, ambiguous := provider.ClosestMatch(name, candidates)
	if ambiguous {
		return ""
	}
	return match
}

// checkTestRun runs in the case of the module under test, after the module.
func (m *module) checkTestRun(run *testRun) {
	m.possible, m.address = 0, ""
	if run.root != "" {
		// Relative files of an assertion are not relative to this module.
		base := *m.base
		base.Functions = builtin.ModuleScope("", "", nil)
		m.base = &base
	}
	// What ignore_changes names keeps the value of the earlier state.
	fromState := run.after && m.ignoresChanges()
	for _, key := range sorted(m.items) {
		name, ok := strings.CutPrefix(key, "var.")
		if !ok || m.items[key].block == nil {
			continue
		}
		if _, supplied := m.assume.values[name]; !supplied && m.attributesOf(m.items[key].block.Body)["default"] == nil {
			m.add("TFCK_TEST", "warning", "The run does not supply the required variable "+name, run.block.DefRange)
		}
	}
	scope := bindings{"run": cty.DynamicVal}
	for key, v := range run.extra {
		if m.items[key] == nil {
			scope[key] = v
		}
	}
	expected := run.content.Attributes["expect_failures"]
	if expected != nil {
		m.expectedFailures(expected)
	}
	for _, b := range run.content.Blocks {
		if prefix, ok := testOverrides[b.Type]; ok {
			m.testOverrideTarget(b, prefix)
		}
		if b.Type == "variables" {
			for _, a := range m.attributesOf(b.Body) {
				if m.items["var."+a.Name] == nil {
					m.add("TFCK_TEST", "warning", "The module under test does not declare the variable "+a.Name, a.NameRange)
				}
			}
		}
		if b.Type != "assert" {
			continue
		}
		attrs := m.attributesOf(b.Body)
		if msg := attrs["error_message"]; msg != nil {
			m.checkReferenceExpr(msg.Expr, scope)
		}
		cond := attrs["condition"]
		if cond == nil || len(cond.Expr.Variables()) == 0 {
			continue
		}
		for _, tr := range cond.Expr.Variables() {
			m.testRunReference(tr, run.names)
		}
		before := m.report.Errors
		m.eval(cond.Expr, scope)
		if expected != nil || run.replaced || fromState || m.report.Errors != before {
			continue
		}
		if native, ok := cond.Expr.(hclsyntax.Expression); ok {
			for _, part := range conjuncts(native, nil) {
				if m.failsForKnownValues(part, scope) {
					m.add("TFCK_TEST", "error", "This assertion fails for the variables of the run", part.Range())
				}
			}
		}
	}
}

// ignoresChanges reports whether some resource in the tree does.
func (m *module) ignoresChanges() bool {
	for _, d := range m.items {
		if d.block == nil || d.block.Type != "resource" {
			continue
		}
		for _, life := range m.blocksOf(d.block.Body, "lifecycle") {
			if m.attributesOf(life.Body)["ignore_changes"] != nil {
				return true
			}
		}
	}
	return slices.ContainsFunc(m.children, (*module).ignoresChanges)
}

func conjuncts(e hclsyntax.Expression, out []hclsyntax.Expression) []hclsyntax.Expression {
	e, _ = unparen(e).(hclsyntax.Expression)
	if x, ok := e.(*hclsyntax.BinaryOpExpr); ok && x.Op == hclsyntax.OpLogicalAnd {
		return conjuncts(x.RHS, conjuncts(x.LHS, out))
	}
	return append(out, e)
}

// failsForKnownValues ignores expressions with unknown parts. Their type can
// be that of a representative, and a comparison across types is always false.
func (m *module) failsForKnownValues(e hclsyntax.Expression, scope bindings) bool {
	ctx := m.context(e, scope)
	for _, tr := range e.Variables() {
		if v, ds := tr.TraverseAbs(ctx); ds.HasErrors() || !v.IsWhollyKnown() {
			return false
		}
	}
	v, ds := e.Value(ctx)
	if ds.HasErrors() || !v.IsKnown() {
		return false
	}
	v, _ = v.Unmark()
	v, err := convert.Convert(v, cty.Bool)
	return err != nil || v.IsNull() || v.False()
}

func (m *module) expectedFailures(a *hcl.Attribute) {
	items, ds := hcl.ExprList(a.Expr)
	if ds.HasErrors() {
		m.add("TFCK_TEST", "error", "expect_failures requires a list of references", a.Expr.Range())
		return
	}
	for _, item := range items {
		tr, ds := hcl.AbsTraversalForExpr(item)
		root := ""
		if !ds.HasErrors() {
			root = tr.RootName()
		}
		key := ""
		if root != "" {
			key = referenceKey(tr)
		}
		switch {
		case root == "check" && len(tr) > 1:
			name := traversalName(tr[1])
			if !slices.ContainsFunc(m.checks, func(b *hcl.Block) bool { return b.Labels[0] == name }) {
				m.add("TFCK_REFERENCE", "error", "Undeclared check block", item.Range())
			}
		case key == "" || root == "local" || root == "module" || root == "run":
			m.addDetails(provider.Details{Expected: "a variable, output, check, resource or data source"}, "TFCK_TEST", "error", "expect_failures requires an object with custom conditions", item.Range())
		case m.items[key] == nil:
			m.undeclared(key, item.Range())
		}
	}
}

func (m *module) testOverrideTarget(b *hcl.Block, prefix string) {
	target := m.attributesOf(b.Body)["target"]
	if target == nil {
		m.add("TFCK_REQUIRED", "error", "Override requires a target", b.DefRange)
		return
	}
	x, ok := unparen(target.Expr).(*hclsyntax.ScopeTraversalExpr)
	if !ok {
		return
	}
	address, _ := parseStateAddress(x.Traversal)
	if address == nil {
		return
	}
	last := address.last().name
	matches := prefix != "" && strings.HasPrefix(last, prefix) || prefix == "" && !strings.HasPrefix(last, "data.") && !strings.HasPrefix(last, "module.")
	if !matches || m.items[address[0].name] == nil {
		m.add("TFCK_TEST", "warning", "The override target is not declared in the module under test, so it has no effect", target.Expr.Range())
	}
}
