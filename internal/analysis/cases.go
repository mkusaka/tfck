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

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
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
		if a := attributes(d.block.Body)["default"]; a != nil {
			if v, ds := a.Expr.Value(nil); !ds.HasErrors() && v.IsWhollyKnown() {
				defaults[name] = input{v, a.Expr.Range(), a.Expr}
			}
		}
		add := func(v cty.Value) {
			out = append(out, assumption{label: key + " is " + provider.Display(v), values: map[string]input{name: {v: v, r: d.block.DefRange}}})
		}
		if d.exact == cty.Bool {
			add(cty.True)
			add(cty.False)
		} else if d.exact == cty.String {
			for _, choice := range sorted(m.refine(inputReference(name)).choices) {
				add(cty.StringVal(choice))
			}
		}
	}
	out = out[:min(len(out), maxAssumptions)]
	if files := m.variableFileAssumptions(defaults); len(files) > 0 {
		return append(out, files...)
	}
	// Published modules often declare an input as optional that they need. That
	// is a contract to review rather than a failing plan.
	if m.Strict && len(defaults) > 0 {
		out = append(out, assumption{label: "every input with a default is omitted", values: defaults})
	}
	return out
}

// variableFileAssumptions combines the defaults with the variable files that
// Terraform loads by itself, and with each other variable file in the root,
// which usually holds the inputs of one environment.
func (m *module) variableFileAssumptions(defaults map[string]input) []assumption {
	base := assumption{label: "Terraform loads its automatic variable files", values: defaults, supplied: true, sources: map[string][]byte{}}
	var auto, selected []string
	// Below the root, only directories without configuration of their own
	// belong to it, such as envs/prod.tfvars.
	var visit func(dir string, depth int)
	visit = func(dir string, depth int) {
		entries, err := os.ReadDir(filepath.Join(m.rootDir, dir))
		if err != nil || depth > 0 && slices.ContainsFunc(entries, func(e os.DirEntry) bool { return configName(e.Name()) }) {
			return
		}
		for _, e := range entries {
			name := e.Name()
			switch {
			case strings.HasPrefix(name, "."):
			case e.IsDir() && depth < 2:
				visit(filepath.Join(dir, name), depth+1)
			case !e.Type().IsRegular() || !strings.HasSuffix(name, ".tfvars") && !strings.HasSuffix(name, ".tfvars.json"):
			case depth > 0 || !automatic(name):
				selected = append(selected, filepath.ToSlash(filepath.Join(dir, name)))
			case name != "terraform.tfvars" && name != "terraform.tfvars.json":
				auto = append(auto, name)
			}
		}
	}
	visit("", 0)
	loaded := false
	for _, name := range append([]string{"terraform.tfvars", "terraform.tfvars.json"}, auto...) {
		next, ok := m.withVariableFile(base, name)
		base, loaded = next, loaded || ok
	}
	var out []assumption
	for _, name := range selected {
		if next, ok := m.withVariableFile(base, name); ok {
			next.label = "using " + name
			out = append(out, next)
		}
	}
	if loaded {
		out = append(out, base)
	}
	return out[:min(len(out), maxAssumptions)]
}

func (m *module) withVariableFile(a assumption, name string) (assumption, bool) {
	src, err := os.ReadFile(filepath.Join(m.rootDir, filepath.FromSlash(name)))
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

// checkAssumptions analyzes the module once per assumption and adds the errors
// that the general analysis cannot decide.
func (m *module) checkAssumptions() {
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
	known, explained := map[Location]bool{}, map[line]bool{}
	for _, d := range m.report.Diagnostics {
		switch {
		case d.Severity == "error":
			known[d.Range] = true
		case d.Code == "TFCK_KEY_COVERAGE" || d.Code == "TFCK_OPTIONAL_USE":
			explained[line{d.Range.File, d.Range.Line}] = true
		}
	}
	opt := m.Options
	opt.Cases, opt.Trace, opt.FixSources, opt.Rules, opt.Query = false, false, false, nil, ""
	if opt.Cache == nil {
		opt.Cache = new(SyntaxCache)
	}
	results := make([][]Diagnostic, len(cases))
	var wg sync.WaitGroup
	slots := make(chan struct{}, runtime.GOMAXPROCS(0))
	for i, c := range cases {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			opt := opt
			opt.assume = &c
			r, err := Analyze(m.ctx, opt)
			if err != nil {
				return
			}
			var found []Diagnostic
			for _, d := range r.Diagnostics {
				if d.Severity != "error" {
					continue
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
	labels := map[site][]string{}
	first := map[site]Diagnostic{}
	var order []site
	for i, found := range results {
		for _, d := range found {
			k := site{d.Code, d.Message, d.Range}
			if labels[k] == nil {
				order, first[k] = append(order, k), d
			}
			labels[k] = append(labels[k], cases[i].label)
		}
	}
	for _, k := range order {
		d, when := first[k], slices.Compact(labels[k])
		text := strings.Join(when[:min(len(when), 3)], ", or when ")
		if len(when) > 3 {
			text += fmt.Sprintf(", and in %d more cases", len(when)-3)
		}
		d.Severity, d.Certainty = "warning", "possible"
		d.Message = strings.TrimSuffix(d.Message, ".") + ", when " + text
		d.ID = ""
		raw, _ := json.Marshal(d)
		d.ID = fmt.Sprintf("%x", sha256.Sum256(raw))[:24]
		m.report.Diagnostics = append(m.report.Diagnostics, d)
	}
}
