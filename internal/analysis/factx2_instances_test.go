package analysis

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/marks"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

func TestZeroInstancesStillCheckStaticConfiguration(t *testing.T) {
	opt := snapshot(t, `action "example_run" "a" {
 count = 0
 provider = []
 config {
   value = var.action_missing
   nested { source = var.nested_missing }
 }
}
resource "terraform_data" "r" {
 count = 0
 input = var.resource_missing
 provisioner "local-exec" { command = "run" }
}
`)
	want := map[int]string{3: "TFCK_META", 5: "TFCK_REFERENCE", 6: "TFCK_REFERENCE", 11: "TFCK_REFERENCE"}
	for _, d := range check(t, opt).Diagnostics {
		if want[d.Range.Line] == d.Code {
			if d.Certainty != "definite" || d.Severity != "error" {
				t.Errorf("static error was downgraded: %+v", d)
			}
			delete(want, d.Range.Line)
		}
	}
	if len(want) > 0 {
		t.Errorf("missing static findings: %v; got %+v", want, check(t, opt).Diagnostics)
	}
}

func TestCountPreservesBoundsAndExpansionBudget(t *testing.T) {
	const src = `variable "n" { type = number }
resource "terraform_data" "a" {
 count = var.n
 input = count.index
}
resource "terraform_data" "b" { count = 1 }
`
	opt := snapshot(t, src)
	for _, tc := range []struct{ lower, limit, want int }{
		{1, 3, 1}, {2, 3, 2}, {0, 3, 0}, {-2, 3, 0},
	} {
		m := factx2Module(t, opt)
		m.budget = tc.limit
		m.items["var.n"].done = true
		m.items["var.n"].val = cty.UnknownVal(cty.Number).Refine().NotNull().NumberRangeLowerBound(cty.NumberIntVal(int64(tc.lower)), true).NewValue()
		m.possible = 3
		v := m.resolve("terraform_data.a")
		u, _ := v.Unmark()
		if !u.Type().IsListType() || u.Range().LengthLowerBound() != tc.want || m.possible != 3 || m.budget != tc.limit-1 {
			t.Errorf("lower=%d limit=%d: value %v, budget %d, possible %d", tc.lower, tc.limit, u, m.budget, m.possible)
		}
	}
	for _, s := range []string{"1", "1.2", "true", "null", `"not a number"`, "-1"} {
		m := factx2Module(t, snapshot(t, `resource "terraform_data" "a" { count = `+s+` }`))
		m.budget = 1
		v := m.resolve("terraform_data.a")
		if (s == "1") != v.Type().IsTupleType() {
			t.Errorf("count %s returned %v", s, v)
		}
		if m.expanding {
			t.Errorf("count %s left expansion phase set", s)
		}
	}
}

func TestCountKeyIsPublicButNotEphemeral(t *testing.T) {
	for _, ephemeral := range []bool{false, true} {
		src := `resource "terraform_data" "item" {
 count = %s
 input = count.index
}
`
		count := "sensitive(2)"
		if ephemeral {
			count = "var.n"
			src = `variable "n" {
 type = number
 ephemeral = true
}
` + src
		}
		opt := snapshot(t, fmt.Sprintf(src, count))
		if !ephemeral {
			opt.Query = `terraform_data.item[1].input`
		}
		r := check(t, opt)
		if ephemeral {
			if r.Errors != 1 || len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "TFCK_EPHEMERAL" || r.Diagnostics[0].Severity != "error" {
				t.Errorf("ephemeral count must be rejected: %+v", r.Diagnostics)
			}
		} else if r.Errors != 0 || r.Answer == nil || r.Answer.Sensitive || !r.Answer.Known || r.Answer.Type != "number" {
			t.Errorf("count indices are public and numeric: answer %+v, findings %+v", r.Answer, r.Diagnostics)
		}
	}
}

func TestEachKnownKeysAndStrictSet(t *testing.T) {
	const src = `variable "entries" { type = set(string) }
resource "terraform_data" "sample" {
 for_each = var.entries
 input = each.value
}
output "failure" { value = [][0] }
`
	for _, tc := range []struct {
		strict, concrete bool
		kind             cty.Type
		value            cty.Value
		nullWarning      bool
	}{
		{true, false, cty.Set(cty.String), cty.UnknownVal(cty.Set(cty.String)), true},
		{false, false, cty.Set(cty.String), cty.UnknownVal(cty.Set(cty.String)), false},
		{true, true, cty.Set(cty.String), cty.UnknownVal(cty.Set(cty.String)), false},
		{true, false, cty.Map(cty.String), cty.UnknownVal(cty.Map(cty.String)), false},
	} {
		config := src
		if tc.kind.IsMapType() {
			config = strings.Replace(src, "set(string)", "map(string)", 1)
		}
		opt := snapshot(t, config)
		opt.Strict, opt.Concrete = tc.strict, tc.concrete
		m := factx2Module(t, opt)
		m.items["var.entries"].val = tc.value
		m.items["var.entries"].done = true
		m.items["var.entries"].origin = "symbolic_input"
		m.run()
		warnings := 0
		for _, d := range m.report.Diagnostics {
			if d.Code == "TFCK_NULL_META" && strings.Contains(d.Message, "set may contain") {
				warnings++
			}
			if d.Address == "output.failure" && d.Certainty != "definite" {
				t.Errorf("expansion changed a sibling's certainty: %+v", d)
			}
		}
		if (warnings == 1) != tc.nullWarning || warnings > 1 || m.expanding || m.possible != 0 {
			t.Errorf("strict=%t concrete=%t %s: warnings=%d; %+v", tc.strict, tc.concrete, tc.kind.FriendlyName(), warnings, m.report.Diagnostics)
		}
	}
	opt := snapshot(t, `variable "entries" { type = object({ north = string, south = string }) }
resource "terraform_data" "sample" {
 for_each = var.entries
 input = each.key
}`)
	m := factx2Module(t, opt)
	decl := m.items["var.entries"]
	decl.done = true
	decl.val = cty.UnknownVal(cty.Object(map[string]cty.Type{"north": cty.String, "south": cty.String})).RefineNotNull()
	v := m.resolve("terraform_data.sample")
	if !v.Type().IsObjectType() || !v.Type().HasAttribute("north") || !v.Type().HasAttribute("south") || !v.GetAttr("north").GetAttr("input").RawEquals(cty.StringVal("north")) || !v.GetAttr("south").GetAttr("input").RawEquals(cty.StringVal("south")) {
		t.Errorf("object keys were not independently evaluated: %#v", v)
	}
}

func TestDynamicScopesAndSourceGates(t *testing.T) {
	opt := snapshot(t, ``)
	m := factx2Module(t, opt)
	m.current = &decl{eachType: cty.Object(map[string]cty.Type{"key": cty.String, "value": cty.Bool})}
	body := factx2Body(t, `dynamic "outer" {
  for_each = [2]
  iterator = each
  content {
    number = each.value
    dynamic "inner" {
      for_each = [each.value + 1]
      content { number = inner.value }
    }
  }
}
regular "literal" { flag = each.value }
`)
	scope := eachBindings(cty.StringVal("root"), cty.True)
	var sources []providerSource
	got := m.nested(body, scope, bindings{}, &sources, 1, "")
	if len(sources) != 3 {
		t.Fatalf("got sources %+v", sources)
	}
	inner, outer, regular := sources[0], sources[1], sources[2]
	if inner.path != "outer.inner." || len(inner.gates) != 2 || outer.path != "outer." || len(outer.gates) != 1 || regular.path != "regular." || len(regular.gates) != 0 {
		t.Errorf("incorrect nesting: %+v", sources)
	}
	if _, ok := outer.scope["each"]; ok {
		t.Error("recorded shadowing iterator as resource each")
	}
	if _, ok := regular.scope["each"]; !ok {
		t.Error("lost resource each after dynamic expansion")
	}
	entry := got["outer"].Instances[0]
	if !entry.Value.GetAttr("number").RawEquals(cty.NumberIntVal(2)) || !entry.Children["inner"].Instances[0].Value.GetAttr("number").RawEquals(cty.NumberIntVal(3)) || !got["regular"].Instances[0].Label.RawEquals(cty.StringVal("literal")) {
		t.Fatalf("incorrect iterator binding or label: %+v", got)
	}
	if m.current.eachType == cty.NilType || len(m.blockGates) != 0 || m.blockPath != "" {
		t.Fatalf("nested expansion left scope changed")
	}
}

func TestDynamicUnknownAndBudgetBounds(t *testing.T) {
	const src = `dynamic "item" {
 for_each = bounded
 content { val = item.value }
}
dynamic "item" {
 for_each = unbounded
 content { val = item.value }
}
dynamic "item" {
 for_each = [1,2,3]
 content { val = item.value }
}
`
	opt := snapshot(t, ``)
	m := factx2Module(t, opt)
	m.budget = 3
	bounded := cty.UnknownVal(cty.List(cty.Number)).Refine().NotNull().CollectionLengthLowerBound(2).CollectionLengthUpperBound(3).NewValue()
	unbounded := cty.UnknownVal(cty.List(cty.Number)).Refine().NotNull().CollectionLengthLowerBound(1).NewValue()
	vals := bindings{}
	got := m.nested(factx2Body(t, src), bindings{"bounded": bounded, "unbounded": unbounded}, vals, nil, 1, "")["item"]
	if !got.UnknownCount || got.AdditionalMin != 5 || got.AdditionalMax != 0 || len(got.Instances) != 3 || m.unevaluated != 0 || m.possible != 0 {
		t.Fatalf("wrong combined bounds or leaked dynamic scope: %+v", got)
	}
	if !got.Instances[0].Sample || !got.Instances[1].Sample || got.Instances[2].Sample || !got.Instances[2].Value.GetAttr("val").RawEquals(cty.NumberIntVal(1)) {
		t.Errorf("wrong samples: %+v", got.Instances)
	}
	private := nestedValue(provider.BlockGroup{UnknownCount: true, Instances: []provider.BlockInstance{{Value: cty.StringVal("payload").Mark("sensitive")}}})
	if marks.Status(private, "sensitive") != "deferred" || private.IsKnown() {
		t.Errorf("dynamic sample not treated as possibly sensitive: %v", private)
	}
	nullLabel := nestedValue(provider.BlockGroup{Instances: []provider.BlockInstance{{Label: cty.NullVal(cty.String), Value: cty.True}}})
	if nullLabel.IsKnown() {
		t.Errorf("derived instance from null label: %v", nullLabel)
	}
}

func TestDynamicEmptyContentProvenance(t *testing.T) {
	m := factx2Module(t, snapshot(t, ``))
	body := factx2Body(t, `dynamic "item" {
 for_each = []
 labels = [var.missing]
 content {
   known = 3
   dependent = item.value
   static "has-label" { literal = true }
   dynamic "nested" {
     for_each = []
     content { literal = false }
   }
 }
}
`)
	var sources []providerSource
	got := m.nested(body, nil, bindings{}, &sources, 1, "")
	if len(got) != 0 || len(sources) != 3 || len(m.report.Diagnostics) != 1 || m.report.Diagnostics[0].Code != "TFCK_REFERENCE" || m.report.Diagnostics[0].Range.Line != 3 {
		t.Fatalf("expected only static diagnostics and provenance for empty expansion: %+v, %+v, %+v", got, sources, m.report.Diagnostics)
	}
	item := sources[2].absent
	if sources[0].path != "item.static." || sources[1].path != "item.nested." || item == nil || item.Value.GetAttr("dependent") != cty.DynamicVal || !item.Value.GetAttr("known").RawEquals(cty.NumberIntVal(3)) {
		t.Errorf("wrong absent content: %+v", sources)
	}
}

func TestProviderOutputAndEmptyInstanceLifetime(t *testing.T) {
	const schema = `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/example/sample":{
  "resource_schemas":{"sample_item":{"block":{"attributes":{"input":{"type":"string","optional":true},"output":{"type":"number","computed":true}}}}},
  "data_source_schemas":{"sample_item":{"block":{"attributes":{"input":{"type":"string","optional":true}}}}}
}}}`
	root := languageTree(t, map[string]string{"schema.json": schema})
	reg, err := provider.Load(filepath.Join(root, "schema.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	opt := snapshot(t, `terraform {
 required_providers { sample = { source = "example/sample" } }
}
variable "token" {
 type = string
 ephemeral = true
}
resource "sample_item" "ordinary" { input = "set" }
resource "sample_item" "empty" {
 count = 0
 input = var.token
}
data "sample_item" "empty" {
 for_each = {}
 input = var.token
}
resource "terraform_data" "builtin" { input = 4 }
`)
	opt.Provider, opt.Query = reg, "sample_item.ordinary.output"
	r := check(t, opt)
	if r.Answer == nil || r.Answer.Known || r.Answer.Type != "number" {
		t.Errorf("a provider output must use its own schema, not the input type: %+v", r.Answer)
	}
	want := map[int]bool{11: true, 15: true}
	for _, d := range r.Diagnostics {
		if d.Code == "TFCK_EPHEMERAL" {
			if !want[d.Range.Line] || d.Certainty != "definite" || d.Severity != "error" {
				t.Errorf("wrong ephemeral argument finding: %+v", d)
			}
			delete(want, d.Range.Line)
		}
	}
	if len(want) != 0 {
		t.Errorf("empty expansions still have to check ephemeral arguments: %+v", r.Diagnostics)
	}
}

func TestUnconfirmedRepresentativeRejectionsAreDeferred(t *testing.T) {
	reg, err := provider.Load("../provider/testdata/aws-schema.json", "../provider/testdata/aws-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	opt := snapshot(t, ``)
	opt.Provider = reg
	m := factx2Module(t, opt)
	resource := provider.ResourceKey("registry.terraform.io/hashicorp/aws", "aws_sqs_queue")
	for _, tc := range []struct {
		name  string
		value cty.Value
		want  string
	}{
		{"possibly omitted", cty.UnknownVal(cty.String), "TFCK-V008"},
		{"known to be set", cty.UnknownVal(cty.String).RefineNotNull(), "TFCK-V010"},
		{"concrete", cty.StringVal("item"), "TFCK-V010"},
	} {
		vals := bindings{"name": tc.value, "delay_seconds": cty.NumberIntVal(1200)}
		baseline := []provider.Diagnostic{
			{Code: "TFCK-V010", Severity: "error", Attribute: "delay_seconds", Message: "Provider rejected the representative."},
			{Code: "TFCK-V006", Severity: "error", Attribute: "name", Message: "A type error is not an RPC rejection."},
		}
		m.confirmRejections(resource, vals, nil, baseline)
		if baseline[0].Code != tc.want || baseline[0].Attribute != "delay_seconds" || baseline[1].Code != "TFCK-V006" || !vals["name"].RawEquals(tc.value) {
			t.Errorf("%s: comparison changed unrelated or original values: %+v", tc.name, baseline)
		}
	}
}

func FuzzProviderDiagnosticPath(f *testing.F) {
	const src = "setting = { field = 1 }\ndynamic \"nest\" {}\nordinary {}\n"
	body := factx2Body(f, src).(*hclsyntax.Body)
	attrs := attributes(body)
	head := hcl.Range{Filename: "main.tf", Start: hcl.InitialPos, End: hcl.InitialPos}
	for _, path := range []string{"setting", "setting.field", "nest", "ordinary", "scope.setting", "scope.setting.field", "", "missing"} {
		for mode := range byte(3) {
			f.Add(path, uint8(0), mode)
			f.Add(path, uint8(1), mode)
		}
	}
	f.Fuzz(func(t *testing.T, path string, depth, mode uint8) {
		if len(path) > 256 {
			t.Skip()
		}
		mode %= 3
		code := []string{"TFCK-V001", "TFCK-V002", "TFCK_EPHEMERAL"}[mode]
		d := provider.Diagnostic{Attribute: path, Code: code, Details: provider.Details{Suggestion: "replacement"}}
		m := &module{session: &session{Options: Options{syntaxMemo: new(syntaxMemo)}, ctx: t.Context()}}
		at, related := m.providerLocation(providerSource{header: head, body: body, attrs: attrs, depth: int(depth)}, &d)
		want, edit := head, false
		parts := strings.Split(path, ".")
		if int(depth) < len(parts) {
			switch parts[depth] {
			case "setting":
				leaf := int(depth) == len(parts)-1
				edit = leaf
				switch {
				case mode == 0 && leaf:
					want = attrs["setting"].NameRange
				case mode != 1 || !leaf:
					want = attrs["setting"].Expr.Range()
				}
			case "nest", "ordinary":
				if mode != 1 {
					want = body.Blocks[0].DefRange()
					if parts[depth] == "ordinary" {
						want = body.Blocks[1].DefRange()
					}
				}
			}
		}
		checkEdit := mode == 0 && int(depth) < len(parts)
		if at != want || len(related) != 0 || checkEdit && (d.Suggestion != "") != edit {
			t.Fatalf("%s path %q at depth %d: range %v related %v edit %t, want range %v edit %t", code, path, depth, at, related, d.Suggestion != "", want, edit)
		}
	})
}

func FuzzDynamicIteratorName(f *testing.F) {
	for _, s := range []string{"each", "local.item", "\"each\"", "(each)", "for", "名", "before-after", "[1]"} {
		f.Add(s, false)
		f.Add(s, true)
	}
	f.Fuzz(func(t *testing.T, src string, override bool) {
		if len(src) > 256 {
			t.Skip()
		}
		const name = "block"
		attrs := hcl.Attributes{}
		want := name
		if override {
			e, ds := hclsyntax.ParseExpression([]byte(src), "main.tf", hcl.InitialPos)
			if ds.HasErrors() {
				return
			}
			attrs["iterator"] = &hcl.Attribute{Expr: e}
			want = ""
			if root, ok := e.(*hclsyntax.ScopeTraversalExpr); ok && len(root.Traversal) == 1 {
				want = root.Traversal.RootName()
			}
			if got := dynamicIterator(name, attrs); got != want {
				t.Fatalf("%q: iterator %q, want %q", src, got, want)
			}
		}
		if got := dynamicIterator(name, nil); got != name {
			t.Fatal("lost default iterator name")
		}
		outer := bindings{want: cty.False, "retained": cty.Zero}
		inner := iteratorScope(outer, want, cty.True)
		if !inner[want].RawEquals(cty.True) || !outer[want].RawEquals(cty.False) {
			t.Fatalf("iterator did not shadow %q", want)
		}
	})
}
