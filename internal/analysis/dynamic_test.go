package analysis

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

func evaluateNested(t *testing.T, source string, scope bindings, budget int) (bindings, Report) {
	t.Helper()
	s := &session{ctx: t.Context(), Options: snapshot(t, source).withShared(), sources: map[string][]byte{}, seen: map[string]bool{}, budget: budget}
	m := s.newModule(nil, ".", "", nil)
	body := s.parse("main.tf", []byte(source)).file.Body
	vals := bindings{}
	m.nested(body, scope, vals, nil, 1, "")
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
		{cty.DynamicVal, 0}, // As for an argument, any value can be right.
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
	const labeled = `{"attributes":{"cidr":{"type":"string","required":true},"derived":{"type":"string","computed":true}}}`
	const part = `{"attributes":{"cidr":{"type":"string","required":true}},"block_types":{"child":{"nesting_mode":"set","block":` + child + `},"limited_child":{"nesting_mode":"set","max_items":1,"block":` + child + `}}}`
	path := filepath.Join(t.TempDir(), "schema.json")
	if err := os.WriteFile(path, []byte(`{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/fixture":{"resource_schemas":{"fixture_rules":{"block":{"block_types":{
		"ingress":{"nesting_mode":"list","block":`+part+`},
		"required":{"nesting_mode":"list","min_items":1,"block":`+child+`},
		"limited":{"nesting_mode":"set","max_items":1,"block":`+child+`},
		"single":{"nesting_mode":"single","block":`+child+`},
		"labeled":{"nesting_mode":"map","block":`+labeled+`}
	}}}, "fixture_minimum":{"block":{"block_types":{"two":{"nesting_mode":"list","min_items":2,"block":`+child+`}}}}}}}}`), 0600); err != nil {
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
		switch d.Code {
		case "TFCK-V001":
			if d.Message != "Unsupported provider argument or block ingress.from_portt." || d.Range.Line != 8 || d.Range.Column != 7 || d.Range.EndColumn != 17 {
				t.Fatal(d)
			}
		case "TFCK-V006":
			if !strings.Contains(d.Message, "ingress.child.cidr") || d.Range.Line != 13 || d.Range.Column != 18 || d.Range.EndColumn != 34 {
				t.Fatal(d)
			}
		}
		got = append(got, d.Code)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("codes = %v; want %v", got, want)
	}
}

func TestNestedProviderRanges(t *testing.T) {
	const source = `variable "nullable" {
  type = string
  default = null
}
variable "non_null" {
  type = string
  nullable = false
}
resource "fixture_rules" "test" {
  misspelled = var.nullable
  required { cidr = "valid" }
  ingress { cidr = "valid" }
  ingress {
    cidr = "valid"
    child { other = "missing cidr" }
  }
  labeled "first" {
    cidr = "valid"
    derived = var.nullable
  }
  labeled "second" {
    cidr = "valid"
    derived = var.non_null
  }
  dynamic "ingress" {
    for_each = [1]
    content {
      cidr = "valid"
      limited_child { cidr = "first" }
      limited_child { cidr = "second" }
    }
  }
  dynamic "single" {
    for_each = [1]
    content { other = "missing cidr" }
  }
  ingress {
    cidr = "valid"
    dynamic "limited_child" {
      for_each = ["first", "second"]
      content { cidr = limited_child.value }
    }
  }
}`
	opt := snapshot(t, source)
	opt.Provider = dynamicSchema(t)
	type location struct{ code, path, text string }
	want := map[int]location{
		10: {"TFCK-V001", "misspelled", "misspelled"},
		15: {"TFCK-V002", "ingress.child.cidr", "child"},
		23: {"TFCK-V003", "labeled.derived", "derived"},
		27: {"TFCK-V005", "ingress.limited_child", "content"},
		35: {"TFCK-V002", "single.cidr", "content"},
		39: {"TFCK-V005", "ingress.limited_child", `dynamic "limited_child"`},
	}
	lines := strings.Split(source, "\n")
	for _, d := range check(t, opt).Diagnostics {
		w, ok := want[d.Range.Line]
		if !ok || d.Code != w.code || !strings.Contains(d.Message, w.path) || d.Range.Line != d.Range.EndLine ||
			lines[d.Range.Line-1][d.Range.Column-1:d.Range.EndColumn-1] != w.text || strings.Contains(d.Message, "second") {
			t.Fatal(d)
		}
		delete(want, d.Range.Line)
	}
	if len(want) != 0 {
		t.Fatal("missing findings", want)
	}
}

func TestNestedProviderOrigins(t *testing.T) {
	const source = `variable "direct" { type = any }
variable "items" { type = map(object({ bad = list(string) })) }
resource "fixture_rules" "test" {
  for_each = var.items
  required { cidr = "valid" }
  ingress { cidr = var.direct }
  ingress { cidr = each.value.bad }
  dynamic "ingress" {
    for_each = { row = { bad = [] } }
    iterator = each
    content { cidr = each.value.bad }
  }
  dynamic "ingress" {
    for_each = [[]]
    iterator = var
    content { cidr = var.value }
  }
}
variable "value" { type = string }`
	opt := snapshot(t, source)
	opt.Provider = dynamicSchema(t)
	opt.Concrete = true
	opt.Files["terraform.tfvars"] = []byte("direct = []\nitems = {\n  row = { bad = [] }\n}\nvalue = \"unrelated\"\n")
	ds := check(t, opt).Diagnostics
	if len(ds) != 4 {
		t.Fatal(ds)
	}
	want := map[Location]int{
		{File: "terraform.tfvars", Line: 1, Column: 10, EndLine: 1, EndColumn: 12}: 6,
		{File: "terraform.tfvars", Line: 3, Column: 17, EndLine: 3, EndColumn: 19}: 7,
		{File: "main.tf", Line: 11, Column: 22, EndLine: 11, EndColumn: 36}:        0,
		{File: "main.tf", Line: 16, Column: 22, EndLine: 16, EndColumn: 31}:        0,
	}
	for _, d := range ds {
		line, ok := want[d.Range]
		if !ok || d.Code != "TFCK-V006" || !strings.Contains(d.Message, "ingress.cidr") ||
			line == 0 && len(d.Related) > 0 || line != 0 && (len(d.Related) != 1 || d.Related[0].File != "main.tf" || d.Related[0].Line != line) {
			t.Fatal(d)
		}
		delete(want, d.Range)
	}
}

func TestJSONProviderRanges(t *testing.T) {
	const source = `{"resource":{"fixture_rules":{"test":{
  "unknown": true,
  "required": [{"cidr":"valid"}],
  "ingress": [{"cidr":[]}]
}}}}`
	opt := snapshot(t, "")
	opt.Files["main.tf.json"] = []byte(source)
	opt.Provider = dynamicSchema(t)
	ds := check(t, opt).Diagnostics
	if len(ds) != 2 || ds[0].Code != "TFCK-V001" || ds[0].Range != (Location{"main.tf.json", 2, 3, 2, 12}) ||
		ds[1].Code != "TFCK-V006" || ds[1].Range != (Location{"main.tf.json", 4, 23, 4, 25}) || !strings.Contains(ds[1].Message, "ingress.cidr") {
		t.Fatal(ds)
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

func TestBoundedDynamicCardinality(t *testing.T) {
	reg := dynamicSchema(t)
	for _, tc := range []struct {
		field, expression, static string
		want                      []string
	}{
		{"single", `var.on ? ["one"] : []`, "", nil},
		{"single", `(local.optional)`, "", nil},
		{"single", `tolist([for v in local.optional : v if var.on])`, "", nil},
		{"single", `toset([for v in local.optional : v])`, "", nil},
		{"single", `var.entry[*].name`, "", nil},
		{"single", `lookup({rule = local.optional}, "rule", ["fallback", "fallback"])`, "", nil},
		{"single", `lookup({(1) = local.optional}, "1")`, "", nil},
		{"single", `try(var.entry.missing, local.optional)`, "", []string{"TFCK-V008:deferred:unknown"}},
		{"single", `try(local.optional, ["fallback"])`, "", nil},
		{"single", `coalesce(var.on ? tolist(["one"]) : null, tolist(["fallback"]))`, "", nil},
		{"single", `concat(local.optional, ["second"])`, "", []string{"TFCK-V008:deferred:unknown"}},
		{"single", `local.optional`, `single { cidr = "static" }`, []string{"TFCK-V008:deferred:unknown"}},
		{"two", `local.optional`, "", []string{"TFCK-V005:error:definite"}},
		{"required", `var.on ? ["one"] : ["two", "three"]`, "", nil},
		{"required", `[for v in (var.on ? ["one"] : ["two"]) : v if var.on]`, "", []string{"TFCK-V008:deferred:unknown"}},
		{"limited", `var.on ? ["one", "two"] : ["three", "four"]`, `limited { cidr = "same" }`, []string{"TFCK-V008:deferred:unknown"}},
	} {
		t.Run(tc.field+"/"+tc.expression, func(t *testing.T) {
			extra, resource := tc.static, "fixture_rules"
			if tc.field == "two" {
				resource = "fixture_minimum"
			} else if tc.field != "required" {
				extra += "\n  required { cidr = \"static\" }"
			}
			opt := snapshot(t, fmt.Sprintf(`variable "on" { type = bool }
variable "entry" { type = object({name = string}) }
locals { optional = var.on ? ["one"] : [] }
resource %q "test" {
  %s
  dynamic %q {
    for_each = %s
    iterator = row
    content { cidr = row.value }
  }
}`, resource, extra, tc.field, tc.expression))
			opt.Provider = reg
			r := check(t, opt)
			var got []string
			for _, d := range r.Diagnostics {
				if d.Severity == "warning" {
					continue
				}
				got = append(got, d.Code+":"+d.Severity+":"+d.Certainty)
				if d.Actual != "" {
					t.Fatal("an unknown count has no actual value", d)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v; want %v: %+v", got, tc.want, r.Diagnostics)
			}
		})
	}
}

func TestDynamicBoundsAfterImplicitSetConversion(t *testing.T) {
	opt := snapshot(t, `variable "label" { type = string }
module "child" {
  source = "./child"
  labels = [var.label, "fixed"]
}`)
	opt.Files["child/main.tf"] = []byte(`variable "labels" { type = set(string) }
resource "fixture_rules" "example" {
  required { cidr = "static" }
  dynamic "single" {
    for_each = var.labels[*]
    content { cidr = single.value }
  }
}`)
	opt.Provider = dynamicSchema(t)
	r := check(t, opt)
	if len(r.Diagnostics) != 1 || r.Errors != 0 || r.Diagnostics[0].Code != "TFCK-V008" {
		t.Fatalf("the input may deduplicate to one label, but may also have two: %+v", r.Diagnostics)
	}
}

func TestDynamicBoundsAddAcrossBlocks(t *testing.T) {
	opt := snapshot(t, `variable "on" { type = bool }
resource "fixture_minimum" "test" {
  dynamic "two" {
    for_each = var.on ? ["one"] : ["two"]
    content { cidr = two.value }
  }
  dynamic "two" {
    for_each = var.on ? ["three"] : ["four"]
    content { cidr = two.value }
  }
}`)
	opt.Provider = dynamicSchema(t)
	if r := check(t, opt); len(r.Diagnostics) != 0 {
		t.Fatal(r.Diagnostics)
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
		{"var.n", []string{"TFCK-V008:deferred:unknown", "TFCK-V010:deferred:unknown", "TFCK-V010:deferred:unknown", "TFCK-V010:error:possible"}},
		{`{ concrete = "known" }`, []string{"TFCK-V010:error:definite", "TFCK-V010:error:definite"}},
		{"[]", nil},
	} {
		opt := snapshot(t, fmt.Sprintf(source, tc.collection))
		opt.Provider = reg
		r := check(t, opt)
		var got []string
		for _, d := range r.Diagnostics {
			if d.Code == "TFCK-V010" && d.Certainty == "possible" && (d.Range.Line != 2 || d.Message != "Provider rejected this configuration (ingress.cidr).") {
				t.Fatal("an ambiguous representative must fall back to the resource header", d)
			}
			got = append(got, d.Code+":"+d.Severity+":"+d.Certainty)
		}
		slices.Sort(got)
		if !slices.Equal(got, tc.want) {
			t.Fatalf("got %v; want %v: %+v", got, tc.want, r.Diagnostics)
		}
	}
}

func TestRPCNestedProviderRanges(t *testing.T) {
	bin := os.Getenv("TFCK_TEST_FIXTURE")
	if bin == "" {
		t.Skip("TFCK_TEST_FIXTURE is not set")
	}
	reg, _ := provider.Load("", "")
	defer reg.Close()
	if err := reg.Attach(t.Context(), bin); err != nil {
		t.Fatal(err)
	}
	const source = `resource "fixture_rules" "test" {
  ingress { cidr = "first" }
  ingress { cidr = "locate" }
  labeled "first" { cidr = "first" }
  dynamic "labeled" {
    for_each = { chosen = "second" }
    labels = [labeled.key]
    content { cidr = labeled.value }
  }
  dynamic "unordered" {
    for_each = [%s]
    content { cidr = unordered.value }
  }
}`
	for _, tc := range []struct {
		items string
		set   Location
	}{
		{`"first"`, Location{"main.tf", 12, 22, 12, 37}},
		{`"first", "second"`, Location{"main.tf", 10, 3, 10, 22}},
	} {
		opt := snapshot(t, fmt.Sprintf(source, tc.items))
		opt.Provider = reg
		want := map[Location]string{
			{File: "main.tf", Line: 3, Column: 20, EndLine: 3, EndColumn: 28}: "ingress.cidr",
			{File: "main.tf", Line: 8, Column: 22, EndLine: 8, EndColumn: 35}: "labeled.cidr",
			tc.set: "unordered.cidr",
		}
		for _, d := range check(t, opt).Diagnostics {
			if attr, ok := want[d.Range]; !ok || d.Code != "TFCK-V010" || d.Severity != "error" || d.Certainty != "definite" ||
				d.Message != "Provider rejected this configuration ("+attr+")." {
				t.Fatal(d)
			}
			delete(want, d.Range)
		}
		if len(want) != 0 {
			t.Fatal("missing RPC findings", want)
		}
	}
}

func TestRPCRepresentativeArgumentMayBeNull(t *testing.T) {
	bin := os.Getenv("TFCK_TEST_FIXTURE")
	if bin == "" {
		t.Skip("TFCK_TEST_FIXTURE is not set")
	}
	reg, _ := provider.Load("", "")
	defer reg.Close()
	if err := reg.Attach(t.Context(), bin); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ delay, code, severity string }{
		{"each.value.delay", "TFCK-V008", "deferred"},
		{"5", "TFCK-V010", "error"},
	} {
		opt := snapshot(t, `variable "items" { type = map(object({ delay = optional(number) })) }
resource "fixture_probe" "test" {
  for_each = var.items
  gate     = "pair"
  delay    = `+tc.delay+`
}`)
		opt.Provider = reg
		r := check(t, opt)
		if len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != tc.code || r.Diagnostics[0].Severity != tc.severity {
			t.Fatal(tc.delay, r.Diagnostics)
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
