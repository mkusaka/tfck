package analysis

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

func evaluateNested(t *testing.T, source string, scope bindings, budget int) (bindings, Report) {
	t.Helper()
	s := &session{ctx: t.Context(), Options: snapshot(t, source), sources: map[string][]byte{}, seen: map[string]bool{}, budget: budget}
	m := s.newModule(nil, ".", "", nil)
	body := s.parse("main.tf", []byte(source)).file.Body
	vals := bindings{}
	m.nested(body, scope, vals)
	return vals, s.finish()
}

func TestDynamicNilScopeAndShadowing(t *testing.T) {
	const source = `dynamic "rule" {
  iterator = local
  for_each = sensitive({ item = 42 })
  content {
    value = local.value
    key = local.key
    dynamic "child" {
      iterator = local
      for_each = [true]
      content { flag = local.value }
    }
  }
}`
	vals, r := evaluateNested(t, source, nil, 10)
	if len(r.Diagnostics) != 0 {
		t.Fatalf("unexpected dynamic diagnostics: %v", r.Diagnostics)
	}
	item := vals["rule"].Index(cty.Zero)
	if !item.GetAttr("value").RawEquals(cty.NumberIntVal(42).Mark("sensitive")) || !item.GetAttr("key").RawEquals(cty.StringVal("item").Mark("sensitive")) || !item.GetAttr("child").Index(cty.Zero).GetAttr("flag").True() {
		t.Fatal("iterator type, mark, or nested shadowing lost")
	}
}

func TestDynamicIncompleteExpansion(t *testing.T) {
	const source = `rule { value = "fixed" }
dynamic "rule" {
  for_each = members
  content { value = rule.value }
}`
	for _, tc := range []struct {
		members  cty.Value
		deferred int
	}{
		{cty.UnknownVal(cty.List(cty.String)), 0},
		{cty.DynamicVal, 1},
		{cty.TupleVal([]cty.Value{cty.StringVal("x"), cty.StringVal("y")}), 1},
	} {
		vals, r := evaluateNested(t, source, bindings{"members": tc.members}, 1)
		if vals["rule"].IsKnown() || r.Deferred != tc.deferred || r.Errors != 0 {
			t.Fatalf("partial dynamic expansion: value=%#v, diagnostics=%v", vals["rule"], r.Diagnostics)
		}
	}
}

func dynamicSchema(t *testing.T) *provider.Registry {
	t.Helper()
	const child = `{"attributes":{"cidr":{"type":"string","required":true},"other":{"type":"string","optional":true}}}`
	const part = `{"attributes":{"cidr":{"type":"string","required":true}},"block_types":{"child":{"nesting_mode":"set","block":` + child + `}}}`
	path := filepath.Join(t.TempDir(), "schema.json")
	if err := os.WriteFile(path, []byte(`{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/fixture":{"resource_schemas":{"fixture_rules":{"block":{"block_types":{
		"ingress":{"nesting_mode":"list","block":`+part+`},
		"required":{"nesting_mode":"list","min_items":1,"block":`+child+`},
		"limited":{"nesting_mode":"set","max_items":1,"block":`+child+`},
		"single":{"nesting_mode":"single","block":`+child+`},
		"labeled":{"nesting_mode":"map","block":`+child+`}
	}}}}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := provider.Load(path, "")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestUnknownDynamicTypos(t *testing.T) {
	const source = `variable "n" { type = map(object({ cidr = string, children = set(object({ cidr = string })) })) }
resource "fixture_rules" "test" {
  required { cidr = "static" }
  dynamic "ingress" {
    for_each = var.n
    content {
      cidr = ingress.value.cidr
      from_portt = ingress.value.cidrr
      dynamic "child" {
        for_each = ingress.value.children
        iterator = entry
        content {
          cidr = [entry.key.cidr]
          other = entry.value.cidrr
        }
      }
    }
  }
}`
	opt := snapshot(t, source)
	opt.Provider = dynamicSchema(t)
	want := []string{"TFCK-V001", "TFCK-V006", "TFCK_EXPRESSION", "TFCK_EXPRESSION"}
	var got []string
	for _, d := range check(t, opt).Diagnostics {
		if d.Severity != "error" || d.Certainty != "possible" {
			t.Fatalf("expected a possible error: %+v", d)
		}
		got = append(got, d.Code)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("codes = %v; want %v", got, want)
	}
}

func TestUnknownDynamicCardinalityAndLabels(t *testing.T) {
	reg := dynamicSchema(t)
	for _, tc := range []struct {
		name, field, typ, body, extra string
		want                          []string
	}{
		{name: "mixed list", field: "required", typ: "list(string)", body: `content { cidr = element(var.names, row.key) }`, extra: `required { cidr = "static" }`},
		{name: "unmet minimum", field: "required", typ: "list(string)", body: `content { cidr = row.value }`, want: []string{"TFCK-V008:deferred:unknown"}},
		{name: "mixed set", field: "limited", typ: "set(string)", body: `content { cidr = row.key }`, extra: `limited { cidr = "static" }`, want: []string{"TFCK-V008:deferred:unknown"}},
		{name: "definite static excess", field: "limited", typ: "set(string)", body: `content { cidr = row.value }`, extra: `limited { cidr = "one" }
  limited { cidr = "two" }`, want: []string{"TFCK-V005:error:definite"}},
		{name: "single", field: "single", typ: "list(string)", body: `content { cidr = row.value.missing }`, want: []string{"TFCK_EXPRESSION:error:possible", "TFCK-V008:deferred:unknown"}},
		{name: "labeled map", field: "labeled", typ: "map(string)", body: `labels = [row.key]
    content { cidr = row.value }`, extra: `labeled "static" { cidr = "static" }`},
		{name: "labeled expression typo", field: "labeled", typ: "map(object({ cidr = string }))", body: `labels = [row.value.missing]
    content { cidr = row.value.cidr }`, want: []string{"TFCK_EXPRESSION:error:possible"}},
		{name: "unknown object value", field: "ingress", typ: "object({ a = object({ cidr = string }) })", body: `content { cidr = row.value.missing }`, want: []string{"TFCK_EXPRESSION:error:possible"}},
		{name: "untyped collection", field: "ingress", typ: "any", body: `content { cidr = row.value.cidr }`, want: []string{"TFCK_DYNAMIC:deferred:unknown"}},
		{name: "known empty", field: "ingress", typ: "list(string)", body: `content { cidr = row.value.missing }`},
		{name: "empty object shape", field: "ingress", typ: "object({})", body: `content { cidr = row.value.missing }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			collection := "var.n"
			if tc.name == "known empty" {
				collection = "[]"
			}
			extra := tc.extra
			if tc.field != "required" {
				extra += `
  required { cidr = "static" }`
			}
			opt := snapshot(t, fmt.Sprintf(`variable "n" { type = %s }
variable "names" { type = list(string) }
resource "fixture_rules" "test" {
  %s
  dynamic %q {
    for_each = %s
    iterator = row
    %s
  }
}`, tc.typ, extra, tc.field, collection, tc.body))
			opt.Provider = reg
			var got []string
			r := check(t, opt)
			for _, d := range r.Diagnostics {
				got = append(got, d.Code+":"+d.Severity+":"+d.Certainty)
			}
			slices.Sort(got)
			slices.Sort(tc.want)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v; want %v: %+v", got, tc.want, r.Diagnostics)
			}
		})
	}
}

func TestUnknownDynamicRPC(t *testing.T) {
	bin := os.Getenv("TFCK_TEST_FIXTURE")
	if bin == "" {
		t.Skip("TFCK_TEST_FIXTURE is not set")
	}
	reg, _ := provider.Load("", "")
	defer reg.Close()
	if err := reg.Attach(t.Context(), bin); err != nil {
		t.Fatal(err)
	}
	const source = `variable "n" { type = map(string) }
resource "fixture_rules" "test" {
  ingress { cidr = "static" }
  dynamic "ingress" {
    for_each = %[1]s
    content { cidr = ingress.value }
  }
  dynamic "unordered" {
    for_each = %[1]s
    content { cidr = unordered.value }
  }
  labeled "static" { cidr = "static" }
  dynamic "labeled" {
    for_each = %[1]s
    labels = [labeled.key]
    content { cidr = labeled.value }
  }
  dynamic "single" {
    for_each = %[1]s
    content { cidr = single.value }
  }
}`
	for _, tc := range []struct {
		collection string
		want       []string
	}{
		{"var.n", []string{"TFCK-V008:deferred:unknown", "TFCK-V010:deferred:unknown", "TFCK-V010:error:possible"}},
		{`{ concrete = "known" }`, []string{"TFCK-V010:error:definite"}},
		{"[]", nil},
	} {
		opt := snapshot(t, fmt.Sprintf(source, tc.collection))
		opt.Provider = reg
		r := check(t, opt)
		var got []string
		for _, d := range r.Diagnostics {
			got = append(got, d.Code+":"+d.Severity+":"+d.Certainty)
		}
		slices.Sort(got)
		if !slices.Equal(got, tc.want) {
			t.Fatalf("got %v; want %v: %+v", got, tc.want, r.Diagnostics)
		}
	}
}

func TestDynamicEmptyStaticReferences(t *testing.T) {
	for _, meta := range []string{"", "count = 0", "for_each = {}"} {
		r := check(t, snapshot(t, `resource "example" "sample" {
  `+meta+`
  dynamic "rule" {
    for_each = []
    iterator = local
    labels = [local.key]
    content {
      source = try(var.missing, "fallback")
      version = local.value.unreachable
      dynamic "inner" {
        iterator = var
        for_each = local.value
        content {
          name = var.value
          value = can(module.missing)
        }
      }
      nested { value = data.example.missing.id }
    }
  }
}`))
		var lines []int
		for _, d := range r.Diagnostics {
			if d.Code == "TFCK_REFERENCE" {
				lines = append(lines, d.Range.Line)
			}
		}
		if r.Errors != 3 || len(lines) != 3 || lines[0] != 8 || lines[1] != 15 || lines[2] != 18 {
			t.Fatalf("meta=%q: unexpected diagnostics %v", meta, r.Diagnostics)
		}
	}
}

func TestDynamicIteratorVisibility(t *testing.T) {
	r := check(t, snapshot(t, `resource "example" "sample" {
  count = 0
  dynamic "part" {
    iterator = local
    for_each = local.missing
    content { active = local.value }
  }
  sibling { active = local.value }
}`))
	if len(r.Diagnostics) != 2 || r.Diagnostics[0].Range.Line != 5 || r.Diagnostics[1].Range.Line != 8 {
		t.Fatal("iterator escaped its labels and content")
	}
}
