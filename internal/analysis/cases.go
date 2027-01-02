package analysis

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/graph"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
	ctyjson "github.com/zclconf/go-cty/cty/json"
)

// An assumption fixes some root inputs to values that their contract permits
// and leaves the others unknown. An error then holds for every caller that
// supplies these values.
type assumption struct {
	label  string
	values map[string]input
	// Values from variable files are what a plan uses, so a rejected input is a
	// finding too. sources holds the text of these files.
	supplied bool
	sources  map[string][]byte
	// unaffected holds the root declarations that do not depend on values. The
	// general analysis has already checked them.
	unaffected      map[string]bool
	test            *testRun
	joint           bool // Two inputs at once.
	files           []string
	defaultsOmitted bool
}

func omittedDefaults(values map[string]input) assumption {
	return assumption{label: "every input with a default is omitted", values: values, defaultsOmitted: true}
}

func (a *assumption) diagnosticCase() Case {
	switch {
	case a.test != nil:
		return Case{Files: []string{a.test.file}}
	case a.supplied:
		return Case{Files: a.files}
	case a.defaultsOmitted:
		return Case{DefaultsOmitted: true, Omitted: sorted(a.values)}
	}
	inputs := make(map[string]json.RawMessage, len(a.values))
	for name, in := range a.values {
		if !in.v.ContainsMarked() {
			if raw, err := ctyjson.Marshal(in.v, in.v.Type()); err == nil {
				inputs[name] = raw
			}
		}
	}
	return Case{Inputs: inputs}
}

func describeCases(cases []*assumption, limit int) (string, []Case, int) {
	shown := cases[:min(len(cases), limit)]
	labels, details := make([]string, 0, len(shown)), make([]Case, 0, len(shown))
	for _, c := range shown {
		labels = append(labels, c.label)
		details = append(details, c.diagnosticCase())
	}
	return strings.Join(labels, ", or when "), details, len(cases) - len(labels)
}

const maxAssumptions = 512

func inputReference(name string) hcl.Expression {
	return &hclsyntax.ScopeTraversalExpr{Traversal: hcl.Traversal{hcl.TraverseRoot{Name: "var"}, hcl.TraverseAttr{Name: name}}}
}

func (m *module) assumptions() []assumption {
	var out []assumption
	defaults := map[string]input{}
	for _, key := range sorted(m.items) {
		name, ok := strings.CutPrefix(key, "var.")
		d := m.items[key]
		if !ok || d.block == nil || d.origin != "symbolic_input" || d.invalid || d.val.ContainsMarked() {
			continue
		}
		if a := m.attributesOf(d.block.Body)["default"]; a != nil {
			if v, ds := a.Expr.Value(nil); !ds.HasErrors() && v.IsWhollyKnown() {
				defaults[name] = input{v, a.Expr.Range(), a.Expr}
			}
		}
		add := func(v cty.Value) {
			out = append(out, assumption{label: key + " is " + provider.Display(v), values: map[string]input{name: {v: v, r: d.block.DefRange}}})
		}
		if d.exact == cty.Bool || d.exact == cty.DynamicPseudoType && defaults[name].v != cty.NilVal && defaults[name].v.Type() == cty.Bool {
			add(cty.True)
			add(cty.False)
		} else if d.exact == cty.String {
			for _, choice := range sorted(m.refine(inputReference(name)).choices) {
				add(cty.StringVal(choice))
			}
		}
	}
	out = append(m.limited(out, "values of inputs"), m.jointAssumptions(out)...)
	files := m.variableFileAssumptions(defaults)
	out = append(append(out, files...), m.limited(m.testCases, "test runs")...)
	if len(files) > 0 {
		return out
	}
	// Published modules often declare an input as optional that they need. That
	// is a contract to review rather than a failing plan.
	if len(defaults) > 0 {
		out = append(out, omittedDefaults(defaults))
	}
	return out
}

// maxJoint bounds the cases of two inputs, which cost as much as any other.
const maxJoint = 32

// jointAssumptions fixes two inputs that one conditional depends on, since
// fixing either of them can leave its condition or an arm open.
func (m *module) jointAssumptions(singles []assumption) []assumption {
	values := map[string][]assumption{}
	for _, c := range singles {
		for name := range c.values {
			values[name] = append(values[name], c)
		}
	}
	var out []assumption
	seen := map[[2]string]bool{}
	together := func(e hcl.Expression) {
		var names []string
		for _, tr := range e.Variables() {
			if tr.RootName() == "var" && len(tr) == 2 {
				if name := traversalName(tr[1]); values[name] != nil && !slices.Contains(names, name) {
					names = append(names, name)
				}
			}
		}
		slices.Sort(names)
		for i, a := range names {
			for _, b := range names[i+1:] {
				pair := [2]string{a, b}
				if seen[pair] || len(out)+len(values[a])*len(values[b]) > maxJoint {
					continue
				}
				seen[pair] = true
				for _, x := range values[a] {
					for _, y := range values[b] {
						both := maps.Clone(x.values)
						maps.Copy(both, y.values)
						out = append(out, assumption{label: x.label + " and " + y.label, values: both, joint: true})
					}
				}
			}
		}
	}
	for _, key := range sorted(m.items) {
		d := m.items[key]
		visit := func(n hclsyntax.Node) hcl.Diagnostics {
			switch x := n.(type) {
			case *hclsyntax.ConditionalExpr:
				together(x)
			case *hclsyntax.BinaryOpExpr:
				if x.Op == hclsyntax.OpLogicalAnd || x.Op == hclsyntax.OpLogicalOr {
					together(x)
				}
			}
			return nil
		}
		if d.block == nil {
			if x, ok := d.expr.(hclsyntax.Expression); ok {
				_ = hclsyntax.VisitAll(x, visit)
			}
		} else if body, ok := d.block.Body.(*hclsyntax.Body); ok && d.block.Type != "variable" {
			_ = hclsyntax.VisitAll(body, visit)
		}
	}
	return out
}

// limited drops the cases above the limit, and says so.
func (m *module) limited(cases []assumption, kind string) []assumption {
	if len(cases) <= maxAssumptions {
		return cases
	}
	dropped := cases[maxAssumptions]
	var at hcl.Range
	for _, name := range sorted(dropped.values) {
		at = dropped.values[name].r
	}
	for _, name := range sorted(dropped.sources) {
		at = hcl.Range{Filename: name, Start: hcl.InitialPos, End: hcl.InitialPos}
	}
	m.add("TFCK_LIMIT", "deferred", fmt.Sprintf("Only %d of %d %s were analyzed as cases", maxAssumptions, len(cases), kind), at)
	return cases[:maxAssumptions]
}

// variableFileAssumptions combines the defaults with the variable files that
// Terraform loads by itself, and with each other variable file in the root,
// which usually holds the inputs of one environment.
func (m *module) variableFileAssumptions(defaults map[string]input) []assumption {
	base := assumption{label: "Terraform loads its automatic variable files", values: defaults, supplied: true, sources: map[string][]byte{}}
	var auto, selected []string
	// Below the root, only directories without configuration of their own
	// belong to it, such as envs/prod.tfvars.
	m.ownFiles(func(dir string, depth int, entry os.DirEntry) {
		name := entry.Name()
		switch {
		case !strings.HasSuffix(name, ".tfvars") && !strings.HasSuffix(name, ".tfvars.json"):
		case depth > 0 || !automatic(name):
			selected = append(selected, filepath.ToSlash(filepath.Join(dir, name)))
		case name != "terraform.tfvars" && name != "terraform.tfvars.json":
			auto = append(auto, name)
		}
	})
	for _, name := range append([]string{"terraform.tfvars", "terraform.tfvars.json"}, auto...) {
		if next, ok := m.withVariableFile(base, name); ok {
			base = next
			base.files = append(base.files, name)
		}
	}
	var out []assumption
	for _, name := range selected {
		if next, ok := m.withVariableFile(base, name); ok {
			next.label, next.files = "using "+name, []string{name}
			out = append(out, next)
		}
	}
	automatic := map[string]input{}
	if len(base.files) > 0 {
		out = append(out, base)
		automatic = base.values
	}
	m.testCases = m.testAssumptions(automatic)
	return m.limited(out, "variable files")
}

// checkVariableFiles reports files that Terraform cannot read, and names that
// are probably misspelled. Terraform ignores a name that is not declared, at
// most with a warning.
func (m *module) checkVariableFiles() {
	var declared []string
	for key := range m.items {
		if name, ok := strings.CutPrefix(key, "var."); ok {
			declared = append(declared, name)
		}
	}
	m.ownFiles(func(dir string, _ int, entry os.DirEntry) {
		name := filepath.ToSlash(filepath.Join(dir, entry.Name()))
		if !strings.HasSuffix(name, ".tfvars") && !strings.HasSuffix(name, ".tfvars.json") || m.sources[name] != nil {
			return
		}
		src, err := m.source(name)
		if err != nil {
			return
		}
		f := m.parse(name, src).file
		if f == nil || f.Body == nil {
			return
		}
		attrs, ds := f.Body.JustAttributes()
		m.diags(ds)
		for _, key := range sorted(attrs) {
			a := attrs[key]
			_, ds := a.Expr.Value(nil)
			m.diags(ds)
			if m.items["var."+key] != nil {
				continue
			}
			if match := closestName(key, declared); match != "" && attrs[match] == nil {
				m.addDetails(provider.Details{Suggestion: match}, "TFCK_REFERENCE", "warning", "No variable "+key+" is declared, so Terraform ignores this value", a.NameRange)
			}
		}
	})
}

func (m *module) withVariableFile(a assumption, name string) (assumption, bool) {
	src, err := m.source(name)
	if err != nil {
		return a, false
	}
	var f *hcl.File
	var ds hcl.Diagnostics
	if strings.HasSuffix(name, ".json") {
		f, ds = hclparse.NewParser().ParseJSON(src, name)
	} else {
		f, ds = hclparse.NewParser().ParseHCL(src, name)
	}
	if ds.HasErrors() || f == nil {
		return a, false
	}
	attrs, ds := f.Body.JustAttributes()
	if ds.HasErrors() {
		return a, false
	}
	a.values, a.sources = maps.Clone(a.values), maps.Clone(a.sources)
	a.sources[name] = src
	for key, attr := range attrs {
		if v, ds := attr.Expr.Value(nil); !ds.HasErrors() {
			a.values[key] = input{v, attr.Expr.Range(), attr.Expr}
		}
	}
	return a, true
}

// declarationGraph numbers the root declarations and links each to those it
// refers to. A nil index means that some references cannot be listed.
func (m *module) declarationGraph() (index map[string]int, edges []graph.Edge) {
	if len(m.stateBlocksOf("import")) > 0 {
		return nil, nil // Import checks need every module instance.
	}
	keys := sorted(m.items)
	index = make(map[string]int, len(keys))
	for i, key := range keys {
		index[key] = i
	}
	for i, key := range keys {
		d := m.items[key]
		var refs []hcl.Traversal
		if d.block == nil {
			refs = m.syntaxOf(d.expr).variables
		} else if body, ok := d.block.Body.(*hclsyntax.Body); ok {
			_ = hclsyntax.VisitAll(body, func(n hclsyntax.Node) hcl.Diagnostics {
				if x, ok := n.(*hclsyntax.ScopeTraversalExpr); ok {
					refs = append(refs, x.Traversal)
				}
				return nil
			})
		} else {
			return nil, nil
		}
		for _, tr := range refs {
			target := referenceKey(tr)
			if root := tr.RootName(); target == "" && (root == "var" || root == "local" || root == "module" || root == "data") {
				return nil, nil // Such as var["name"].
			}
			if to, ok := index[target]; ok {
				edges = append(edges, graph.Edge{From: i, To: to})
			}
		}
	}
	return index, edges
}

// unaffectedBy leaves out inputs, because an assumed value can break the
// validation of another one.
func unaffectedBy(values map[string]input, index map[string]int, edges []graph.Edge) map[string]bool {
	if index == nil {
		return nil
	}
	affected := make([]bool, len(index))
	for name := range values {
		if i, ok := index["var."+name]; ok {
			affected[i] = true
		}
	}
	graph.Spread(affected, edges)
	out := map[string]bool{}
	for key, i := range index {
		if !affected[i] && !strings.HasPrefix(key, "var.") {
			out[key] = true
		}
	}
	return out
}

func (m *module) stateBlocksOf(kind string) hcl.Blocks {
	var out hcl.Blocks
	for _, b := range m.stateBlocks {
		if b.Type == kind {
			out = append(out, b)
		}
	}
	return out
}

// checkAssumptions analyzes the module once per assumption and adds the errors
// that the general analysis cannot decide.
func (m *module) checkAssumptions() {
	m.checkVariableFiles()
	cases := m.assumptions()
	if len(cases) == 0 {
		return
	}
	type site struct {
		code, message string
		at            Location
	}
	type line struct {
		file string
		n    int
	}
	known, explained, valued := map[Location]bool{}, map[line]bool{}, map[line]bool{}
	for _, d := range m.report.Diagnostics {
		switch {
		case d.Severity == "error":
			known[d.Range] = true
		case d.Code == "TFCK_KEY_COVERAGE" || d.Code == "TFCK_OPTIONAL_USE":
			explained[line{d.Range.File, d.Range.Line}] = true
		case d.Code == "TFCK_VALUE":
			valued[line{d.Range.File, d.Range.Line}] = true
		}
	}
	opt := m.Options
	opt.Cases, opt.Trace, opt.FixSources, opt.Rules, opt.Query = false, false, false, nil, ""
	opt.Base = ""
	results := make([][]Diagnostic, len(cases))
	var wg sync.WaitGroup
	var failed atomic.Int64
	slots := make(chan struct{}, runtime.GOMAXPROCS(0))
	var index map[string]int
	var edges []graph.Edge
	if !m.wholeCases {
		index, edges = m.declarationGraph()
	}
	for i, c := range cases {
		c.unaffected = unaffectedBy(c.values, index, edges)
		if c.joint {
			// What depends on one of the inputs only is covered by its own cases.
			for name, v := range c.values {
				maps.Copy(c.unaffected, unaffectedBy(map[string]input{name: v}, index, edges))
			}
		}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			opt := opt
			opt.assume = &c
			if c.test != nil && c.test.root != "" {
				opt.Root = c.test.root
				opt.Files = rebaseFiles(m.Files, m.rootDir, opt.Root)
				c.unaffected = nil
			}
			r, err := Analyze(m.ctx, opt)
			if err != nil {
				failed.Add(1)
				return
			}
			var found []Diagnostic
			for _, d := range r.Diagnostics {
				if c.test != nil && d.Range.File == c.test.file {
					if d.Severity == "warning" && d.Code == "TFCK_TEST" || d.Severity == "error" && d.Certainty == "definite" {
						found = append(found, d)
					}
					continue
				}
				if c.test != nil && (c.test.root != "" || c.test.replaced || c.test.content.Attributes["expect_failures"] != nil) {
					continue
				}
				if d.Severity != "error" || strings.HasPrefix(d.Code, "TFCK-V") && valued[line{d.Range.File, d.Range.Line}] {
					continue // TFCK_VALUE points to the value itself.
				}
				if strings.Contains(d.Message, "unknown function") || strings.HasSuffix(d.Message, "function arguments") {
					if m.misused[fmt.Sprint(d.Range.File, ":", d.Range.Line)] {
						continue
					}
				}
				// A failed condition is a message from the author to the caller.
				// An instance that may not exist can depend on the same assumption.
				report, void := caseFinding(c.supplied, strings.HasPrefix(d.Address, "var."), d.Code == "TFCK_CONDITION",
					d.Certainty == "definite", known[d.Range] || !c.supplied && explained[line{d.Range.File, d.Range.Line}])
				if void {
					return
				}
				if report {
					found = append(found, d)
				}
			}
			results[i] = found
		})
	}
	wg.Wait()
	if n := failed.Load(); n > 0 && m.ctx.Err() == nil {
		m.add("TFCK_LIMIT", "deferred", fmt.Sprintf("%d of %d cases could not be analyzed", n, len(cases)), hcl.Range{Filename: sorted(m.sources)[0], Start: hcl.InitialPos, End: hcl.InitialPos})
	}
	bySite, every := map[site][]*assumption{}, map[site][]*assumption{}
	first := map[site]Diagnostic{}
	joint := map[site]bool{}
	var order []site
	for i, found := range results {
		for _, d := range found {
			k := site{d.Code, d.Message, d.Range}
			every[k] = append(every[k], &cases[i])
			if cases[i].joint && bySite[k] != nil && !joint[k] {
				continue // One of the inputs is enough.
			}
			joint[k] = cases[i].joint
			if bySite[k] == nil {
				order, first[k] = append(order, k), d
			}
			bySite[k] = append(bySite[k], &cases[i])
		}
	}
	for _, k := range order {
		d := first[k]
		if testFileName(filepath.Base(d.Range.File)) {
			m.report.Diagnostics = append(m.report.Diagnostics, d)
			if d.Severity == "error" {
				m.report.Errors++
			}
			continue
		}
		when := slices.CompactFunc(bySite[k], func(a, b *assumption) bool { return a.label == b.label })
		text, details, more := describeCases(when, 3)
		if more > 0 {
			text += fmt.Sprintf(", and in %d more cases", more)
		}
		d.Severity, d.Certainty = "warning", "possible"
		d.Message = strings.TrimSuffix(d.Message, ".") + ", when " + text
		// Keep case details out of the fingerprint.
		d.ID = ""
		raw, _ := json.Marshal(d)
		d.ID = fmt.Sprintf("%x", sha256.Sum256(raw))[:24]
		_, unabridged, _ := describeCases(every[k], len(every[k]))
		d.Cases, d.MoreCases, d.AllCases = details, more, unabridged
		m.report.Diagnostics = append(m.report.Diagnostics, d)
	}
}
