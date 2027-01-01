package analysis

import (
	"fmt"
	"slices"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

func TestDynamicGroupLabels(t *testing.T) {
	for _, tc := range []struct {
		labels string
		want   cty.Value
	}{
		{"[]", cty.NilVal},
		{`[item.key]`, cty.StringVal("blue")},
		{`tolist([item.key])`, cty.StringVal("blue")},
		{`[4]`, cty.StringVal("4")},
		{`["a", "b"]`, cty.DynamicVal},
		{`[{}]`, cty.DynamicVal},
		{`null`, cty.DynamicVal},
		{`false`, cty.DynamicVal},
		{`unknown`, cty.DynamicVal},
		{`sensitive([item.key])`, cty.StringVal("blue").Mark("sensitive")},
	} {
		t.Run(tc.labels, func(t *testing.T) {
			const src = `dynamic "item" {
  for_each = {blue = 2}
  labels = %s
  content { number = item.value }
}
`
			data := fmt.Appendf(nil, src, tc.labels)
			file, ds := hclsyntax.ParseConfig(data, "main.tf", hcl.InitialPos)
			if ds.HasErrors() {
				t.Fatal(ds)
			}
			opt := Options{Root: t.TempDir()}.withShared()
			s := &session{Options: opt, rootDir: opt.Root, budget: 1, ctx: t.Context(), seen: map[string]bool{}, sources: map[string][]byte{"main.tf": data}}
			m := s.newModule(nil, ".", "", nil)
			scope := bindings{"unknown": cty.UnknownVal(cty.List(cty.String))}
			var sources []providerSource
			values := bindings{}
			got := m.nested(file.Body, scope, values, &sources, 1, "")["item"]
			if len(got.Instances) != 1 || len(sources) != 1 || got.UnknownCount || got.Instances[0].Source != 1 || sources[0].path != "item." || len(sources[0].gates) != 1 || len(m.blockGates) != 0 || m.blockPath != "" {
				t.Fatalf("bad generated block: %+v, %+v", got, sources)
			}
			item := got.Instances[0]
			if !item.Label.RawEquals(tc.want) || !item.Value.GetAttr("number").RawEquals(cty.NumberIntVal(2)) {
				t.Fatalf("bad label or iterator value: %+v, want label %v", item, tc.want)
			}
			switch {
			case tc.want == cty.NilVal:
				if !values["item"].RawEquals(cty.TupleVal([]cty.Value{item.Value})) {
					t.Errorf("unlabeled blocks should be ordered: %v", values)
				}
			case tc.want.IsKnown() && !tc.want.IsMarked():
				if !values["item"].RawEquals(cty.ObjectVal(bindings{tc.want.AsString(): item.Value})) {
					t.Errorf("labeled blocks should be keyed by label: %v", values)
				}
			default:
				if v := values["item"]; v.IsKnown() || v.IsMarked() != tc.want.IsMarked() {
					t.Errorf("guessed or exposed a label: %v", v)
				}
			}
		})
	}
}

func TestDynamicIteratorTypes(t *testing.T) {
	S, N, B, D := cty.String, cty.Number, cty.Bool, cty.DynamicPseudoType
	for _, tc := range []struct{ collection, key, value cty.Type }{
		{cty.List(B), N, B}, {cty.Map(N), S, N}, {cty.Set(S), S, S},
		{cty.EmptyTuple, N, D}, {cty.Tuple([]cty.Type{B, B}), N, B}, {cty.Tuple([]cty.Type{N, S, N}), N, D},
		{cty.Object(map[string]cty.Type{"one": S, "two": S}), S, S},
		{cty.Object(map[string]cty.Type{"one": N, "two": B}), S, D}, {D, D, D},
	} {
		k, v := dynamicElement(tc.collection)
		if !k.Type().Equals(tc.key) || !v.Type().Equals(tc.value) || k.IsKnown() || v.IsKnown() {
			t.Fatalf("%s: got key=%v, value=%v", tc.collection.FriendlyName(), k, v)
		}
		if k.Range().DefinitelyNotNull() != (tc.key != D && !tc.collection.IsSetType()) {
			t.Errorf("%s: wrong key nullability %v", tc.collection.FriendlyName(), k)
		}
	}
}

func TestAssignmentTraceInstances(t *testing.T) {
	r := check(t, snapshot(t, `variable "size" { type = number }
resource "terraform_data" "known" {
  count = 2
  input = count.index
}
resource "terraform_data" "unknown" {
  count = var.size
  input = count.index
}
`))
	var got []string
	for _, n := range r.Nodes {
		if n.Address == "terraform_data.known.input" || n.Address == "terraform_data.unknown.input" || n.Address == "terraform_data.unknown.count.index" {
			got = append(got, fmt.Sprintf("%s %s %d %t %t", n.Address, n.Kind, n.Instance, n.Virtual, n.Known))
		}
	}
	slices.Sort(got)
	want := []string{
		"terraform_data.known.input assignment 1 false true", "terraform_data.known.input assignment 2 false true",
		"terraform_data.unknown.count.index binding 1 true false", "terraform_data.unknown.input assignment 1 true false",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestProviderFindingBoundary(t *testing.T) {
	const file, field = "main.tf", "input.private-key"
	src := []byte("input = { a = 1 }\nother {}\ndynamic \"target\" {}\n")
	f, ds := hclsyntax.ParseConfig(src, file, hcl.InitialPos)
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	const message = "Provider diagnostic (" + field + ")."
	reg, err := provider.Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []bool{false, true} {
		s := &session{Options: Options{Provider: reg, syntaxMemo: new(syntaxMemo)}, sources: map[string][]byte{file: src}, seen: map[string]bool{}}
		m := &module{session: s, base: &hcl.EvalContext{}}
		if private {
			s.environment = map[string]string{}
		}
		body := f.Body.(*hclsyntax.Body)
		origin := providerSource{body: body, attrs: attributes(body), header: hcl.Range{Filename: file, Start: hcl.InitialPos, End: hcl.InitialPos}}
		m.addProviderDiagnostics("terraform_data", origin, true, nil, []provider.Diagnostic{
			{Code: "TFCK-V001", Severity: "error", Attribute: field, Message: message, Possible: true, Details: provider.Details{Suggestion: "not an editable nested argument"}},
			{Code: "TFCK-V006", Severity: "error", Attribute: field, Message: message},
			{Code: "TFCK-V003", Severity: "error", Attribute: "target", Message: "invalid dynamic target"},
			{Code: "TFCK-V002", Severity: "error", Attribute: "target", Message: "missing required argument"},
		})
		d := s.report.Diagnostics
		if len(d) != 4 || d[0].Certainty != "possible" || d[0].Suggestion != "" || d[1].Certainty != "definite" || s.ruleSource != "" || d[2].Range.Line != 3 || d[3].Range.Line != 1 {
			t.Fatalf("wrong range, edit, or certainty: %+v", d)
		}
		if private && (d[0].Message != "Unsupported provider argument or block." || d[1].Message != "Provider diagnostic.") || !private && (d[0].Message != message || d[1].Message != message) {
			t.Fatalf("invalid redaction: %+v", d)
		}
	}
}
