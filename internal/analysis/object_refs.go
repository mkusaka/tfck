package analysis

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

// staticFinding waits until evaluation has had a chance to say more about the
// same place.
type staticFinding struct {
	level, code, message, address string
	details                       provider.Details
	at                            hcl.Range
}

// checkObjectReferences applies the rules that Terraform checks without
// values. They hold in every branch, and inside try and can as well: names of
// one word, instance keys, and the attributes in the schema of a resource.
func (m *module) checkObjectReferences(e hcl.Expression, vars bindings) {
	if m.assume != nil {
		return // The analysis without assumptions has done it.
	}
	add := func(code, message string, details provider.Details, at hcl.Range) {
		m.addStatic(staticFinding{"error", code, message, m.address, details, at})
	}
	m.checkCalls(e)
	var indexed map[hcl.Range]hcl.Traversal
	for _, tr := range m.syntaxOf(e).variables {
		root := tr.RootName()
		if _, scoped := vars[root]; scoped {
			continue
		}
		if len(tr) == 1 {
			if indexed == nil {
				indexed = indexedTraversals(e)
			}
			if len(indexed[tr.SourceRange()]) == 0 && identifier(root) {
				add("TFCK_REFERENCE", root+" is no reference. A string needs quotes, and an object needs its type and name", provider.Details{Suggestion: fmt.Sprintf("%q", root)}, tr.SourceRange())
			}
			continue
		}
		key, n := resourceReference(tr)
		d := m.items[key]
		if n == 0 || d == nil || d.block == nil || d.deferred || d.block.Type != "resource" && d.block.Type != "data" {
			continue
		}
		path := tr[n:]
		if len(path) == 0 {
			if indexed == nil {
				indexed = indexedTraversals(e)
			}
			path = indexed[tr.SourceRange()]
		}
		if len(path) == 0 {
			continue
		}
		attrs := m.attributesOf(d.block.Body)
		if index, ok := path[0].(hcl.TraverseIndex); ok {
			literal := index.Key != cty.NilVal && index.Key.IsKnown()
			if literal && attrs["count"] == nil && attrs["for_each"] == nil {
				add("TFCK_REFERENCE", key+" has neither count nor for_each, so it has no instance keys. try and can cannot catch this", provider.Details{Suggestion: key}, path[0].SourceRange())
				continue
			}
			path = path[1:]
		} else if a, ok := path[0].(hcl.TraverseAttr); ok && (attrs["count"] != nil || attrs["for_each"] != nil) {
			mode, example := "count", key+"[0]"
			if attrs["count"] == nil {
				mode, example = "for_each", key+"[KEY]"
			}
			add("TFCK_REFERENCE", key+" has "+mode+", so "+a.Name+" needs an instance key. try and can cannot catch this", provider.Details{Expected: example + "." + a.Name}, a.SrcRange)
			continue
		}
		t := m.Provider.Type(m.resourceSchema(d.block, attrs))
		for _, step := range path {
			a, ok := step.(hcl.TraverseAttr)
			if ok && t.IsObjectType() && !t.HasAttribute(a.Name) {
				add("TFCK_EXPRESSION", "Unsupported attribute "+a.Name, attributeDetails(t, a.Name), a.SrcRange)
				break
			}
			if t = traversedType(t, hcl.Traversal{step}); t == cty.NilType || t == cty.DynamicPseudoType {
				break
			}
		}
	}
}

func (m *module) addStatic(f staticFinding) {
	if !slices.Contains(m.static, f) {
		m.static = append(m.static, f)
	}
}

// checkCalls looks for functions that do not exist and wrong numbers of
// arguments. Terraform notices them only once it evaluates the call, so they
// can hide in a branch, a loop over nothing or try.
func (m *module) checkCalls(e hcl.Expression) {
	native, ok := e.(hclsyntax.Expression)
	if !ok {
		return
	}
	_ = hclsyntax.VisitAll(native, func(n hclsyntax.Node) hcl.Diagnostics {
		x, ok := n.(*hclsyntax.FunctionCallExpr)
		name := ""
		if ok {
			name = strings.TrimPrefix(x.Name, "core::")
		}
		if !ok || strings.Contains(name, "::") {
			return nil
		}
		add := func(message string, details provider.Details, at hcl.Range) {
			m.addStatic(staticFinding{"warning", "TFCK_EXPRESSION", message, m.address, details, at})
		}
		f, known := m.base.Functions[name]
		if !known {
			details := provider.Names(name, maps.Keys(m.base.Functions))
			details.Expected = ""
			add("Call to unknown function "+name, details, x.NameRange)
			return nil
		}
		least := len(f.Params())
		switch {
		case x.ExpandFinal:
		case len(x.Args) < least:
			add("Not enough function arguments for "+name, provider.Details{Expected: fmt.Sprintf("at least %d", least), Actual: fmt.Sprint(len(x.Args))}, x.CloseParenRange)
		case len(x.Args) > least && f.VarParam() == nil:
			add("Too many function arguments for "+name, provider.Details{Expected: fmt.Sprint(least), Actual: fmt.Sprint(len(x.Args))}, x.Args[least].Range())
		}
		return nil
	})
}

// reportStatic adds the findings where evaluation reported no error.
func (m *module) reportStatic() {
	address, possible, validating := m.address, m.possible, m.validating
	defer func() { m.address, m.possible, m.validating = address, possible, validating }()
	m.possible, m.validating = 0, false
	type line struct {
		file string
		n    int
	}
	errors := map[line][]Location{}
	for _, d := range m.report.Diagnostics {
		if d.Severity == "error" {
			errors[line{d.Range.File, d.Range.Line}] = append(errors[line{d.Range.File, d.Range.Line}], d.Range)
		}
	}
	for _, f := range m.static {
		at := m.loc(f.at)
		if f.code == "TFCK_EXPRESSION" && f.level == "error" { // An attribute of a schema.
			if m.schemaRefs == nil {
				m.schemaRefs = map[string]bool{}
			}
			m.schemaRefs[fmt.Sprint(at.File, ":", at.Line)] = true
		}
		if slices.ContainsFunc(errors[line{at.File, at.Line}], func(r Location) bool {
			return r.EndLine > r.Line || r.Column <= at.EndColumn && at.Column <= r.EndColumn
		}) {
			continue
		}
		m.address = f.address
		if m.addDetails(f.details, f.code, f.level, f.message, f.at) != nil && f.level == "warning" {
			if m.misused == nil {
				m.misused = map[string]bool{}
			}
			m.misused[fmt.Sprint(at.File, ":", at.Line)] = true
		}
	}
	m.static = nil
}
