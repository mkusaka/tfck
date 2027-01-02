package analysis

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/mkusaka/tfck/internal/provider/source"
)

// Each case was compared with Terraform 1.15.0.
func TestConditionFromText(t *testing.T) {
	for value, want := range map[string]string{`tostring(local.b)`: "", `local.b ? "false" : "true"`: "Failed precondition", `local.b ? "1" : "false"`: "", "local.b ? 1 : 0": "Failed precondition"} {
		r := check(t, snapshot(t, "locals { b = true }\nresource \"terraform_data\" \"a\" {\nlifecycle {\nprecondition {\ncondition = "+value+"\nerror_message = \"m\"\n}\n}\n}"))
		got := ""
		for _, d := range r.Diagnostics {
			if d.Code == "TFCK_CONDITION" {
				got = d.Message
			}
		}
		if got != want {
			t.Errorf("%s: %q, want %q", value, got, want)
		}
	}
}

func TestStrictNullInParentheses(t *testing.T) {
	opt := snapshot(t, "variable \"l\" { type = list(string) }\noutput \"o\" { value = length((var.l)) }\noutput \"i\" { value = (var.l)[0] }")
	opt.Strict = true
	var at []string
	for _, d := range check(t, opt).Diagnostics {
		if d.Code == "TFCK_NULL_USE" {
			at = append(at, d.Message)
		}
	}
	if len(at) != 2 {
		t.Errorf("got %d findings, want 2: %s", len(at), strings.Join(at, "\n"))
	}
}

func TestChoicesThatDifferInCase(t *testing.T) {
	d := scalarDomain{choices: map[string]hcl.Range{"fast": {}}}
	for _, fold := range []bool{false, true} {
		rule := provider.Constraint{Kind: "enum", Values: []string{"FAST"}, IgnoreCase: fold}
		if got := d.catalogMismatch([]provider.Constraint{rule}).value.IsNull(); fold != (d.catalogMismatch([]provider.Constraint{rule}).value == validationWitness{}.value) {
			t.Error(fold, got)
		}
	}
}

func TestFindingsThatTerraformConfirms(t *testing.T) {
	const input = "variable \"k\" {\ntype = string\nvalidation {\ncondition = contains([\"a\"], var.k)\nerror_message = \"m\"\n}\n}\n"
	for _, tc := range []struct {
		code, source string
		want         int
	}{
		{"TFCK_KEY_COVERAGE", input + `output "o" { value = lookup({ a = { label = 1 } }, var.k, {}).label }`, 0},
		{"TFCK_KEY_COVERAGE", input + `output "o" { value = lookup({ b = { label = 1 } }, var.k, {}).label }`, 1},
		{"TFCK_DEFAULT_INVALID", "variable \"v\" {\ntype = object({ ok = optional(bool) })\ndefault = {}\nvalidation {\ncondition = var.v.ok\nerror_message = \"m\"\n}\n}", 1},
		{"TFCK_DEFAULT_INVALID", "variable \"v\" {\ntype = number\ndefault = 1\nvalidation {\ncondition = tostring(var.v == 1)\nerror_message = \"m\"\n}\n}", 0},
		{"TFCK_HIDDEN_ATTRIBUTE", `variable "o" { type = object({ name = string }) }
output "r" { value = can((var.o)[("naem")]) }`, 1},
	} {
		got := 0
		for _, d := range check(t, snapshot(t, tc.source)).Diagnostics {
			if d.Code == tc.code {
				got++
			}
		}
		if got != tc.want {
			t.Errorf("%s: %d findings, want %d\n%s", tc.code, got, tc.want, tc.source)
		}
	}
}

// Terraform reports the same four errors for a module without instances.
func TestModuleWithoutInstances(t *testing.T) {
	files := map[string]string{
		"main.tf": `variable "names" { type = list(string) }
module "off" {
  source = "./c"
  count  = 0
  n      = "x"
  names  = var.names
}
module "none" {
  source   = "./c"
  for_each = {}
  n        = 1
  names    = []
}
output "o" { value = module.off[*].size }
`,
		"c/main.tf": `variable "n" { type = number }
variable "names" { type = list(string) }
locals {
  bad  = length(1)
  fine = var.names[3]
  one  = var.n + 1
}
resource "terraform_data" "a" {
  count = length(var.names)
  inpt  = 1
}
resource "terraform_data" "b" { input = terraform_data.a[0].id }
module "deep" { source = "./d" }
output "size" { value = local.one }
`,
		"c/d/main.tf": "resource \"terraform_data\" \"deep\" {\n  nope = true\n}\n",
	}
	got := map[string]bool{}
	for _, d := range check(t, Options{Root: languageTree(t, files)}).Diagnostics {
		if d.Severity == "error" {
			got[fmt.Sprintf("%s:%d %s", d.Range.File, d.Range.Line, d.Code)] = true
		}
	}
	want := map[string]bool{"c/d/main.tf:2 TFCK-V001": true, "c/main.tf:4 TFCK_EXPRESSION": true, "c/main.tf:10 TFCK-V001": true, "main.tf:5 TFCK_TYPE": true}
	if !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestPlacesBehindEscapesInJSON(t *testing.T) {
	const line = `{"output":{"o":{"value":"\u00e9\ud83d\ude00 \"q\" ${var.\u006eope} é ${var.other}"}}}`
	r := check(t, Options{Root: languageTree(t, map[string]string{"main.tf.json": line})})
	got := map[string]bool{}
	for _, d := range r.Diagnostics {
		runes := []rune(line)
		got[string(runes[d.Range.Column-1:d.Range.EndColumn-1])] = true
	}
	if want := map[string]bool{`var.\u006eope`: true, "var.other": true}; !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestTooManyCases(t *testing.T) {
	files := map[string]string{"main.tf": "variable \"v\" {\n  type = string\n}\n"}
	for i := range maxAssumptions + 3 {
		files[fmt.Sprintf("env%d.tfvars", i)] = "v = \"a\"\n"
	}
	r := check(t, Options{Root: languageTree(t, files), Cases: true})
	if len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "TFCK_LIMIT" || !strings.Contains(r.Diagnostics[0].Message, "512 of 515 variable files") || r.Deferred != 1 {
		t.Errorf("got %v with %d deferred, want a note about the files left out", r.Diagnostics, r.Deferred)
	}
}

func TestJSONBlocks(t *testing.T) {
	const head = "{\"variable\":{\"names\":{\"type\":\"list(string)\"}},\"resource\":{\"fixture_rules\":{\"test\":{\"required\":[{\"cidr\":\"a\"}],"
	for body, want := range map[string]string{
		`"dynamic":{"ingress":{"for_each":"${var.names}","content":{"cidr":"${ingress.value}"}}}`:                                                           "",
		`"dynamic":[{"ingress":{"for_each":"${var.names}","iterator":"row","content":{"cidr":"${row.value}"}}}]`:                                            "",
		`"dynamic":{"ingress":{"for_each":"${var.names}","content":{"cidrr":"${ingress.value}"}}}`:                                                          "TFCK-V001",
		`"dynamic":{"ingress":{"for_each":"${var.names}","content":{"cidr":"${row.value}"}}}`:                                                               "TFCK_REFERENCE",
		`"dynamic":{"ingress":{"for_each":"${[for n in var.names : { name = n }]}","iterator":"resource","content":{"cidr":"${resource.value.name}"}}}`:     "",
		`"dynamic":[{"ingress":[{"for_each":"${[for n in var.names : { name = n }]}","iterator":"resource","content":{"cidr":"${resource.value.name}"}}]}]`: "",
		`"dynamic":{"ingress":{"for_each":"${[for n in var.names : { name = n }]}","iterator":"row","content":{"cidr":"${resource.value.name}"}}}`:          "TFCK_REFERENCE",
		`"ingress":null`: "",
	} {
		opt := snapshot(t, "")
		opt.Files["main.tf.json"] = []byte(head + body + "}}}}")
		opt.Provider = dynamicSchema(t)
		got := ""
		for _, d := range check(t, opt).Diagnostics {
			if d.Severity == "error" {
				got = d.Code
			}
		}
		if got != want {
			t.Errorf("%s: %q, want %q", body, got, want)
		}
	}
}

func TestMoveFromSensitiveCount(t *testing.T) {
	r := check(t, snapshot(t, "variable \"n\" {\ntype = number\nsensitive = true\n}\nresource \"terraform_data\" \"b\" {\ncount = nonsensitive(var.n)\ninput = var.n\n}\nmoved {\nfrom = terraform_data.b[0]\nto = terraform_data.c\n}\nresource \"terraform_data\" \"c\" {}"))
	for _, d := range r.Diagnostics {
		if d.Code == "TFCK_EVAL" {
			t.Error(d)
		}
	}
}

// An editor has both the root and the module that a test runs instead.
func TestOtherModuleWithUnsavedRoot(t *testing.T) {
	files := map[string]string{
		"main.tf":       "output \"o\" { value = 1 }\n",
		"other/main.tf": "output \"o\" { value = 2 }\n",
		"a.tftest.hcl":  "run \"a\" {\nmodule {\nsource = \"./other\"\n}\nassert {\ncondition = output.o == 1\nerror_message = \"m\"\n}\n}\n",
	}
	opt := Options{Root: languageTree(t, files), Cases: true}
	want := check(t, opt)
	opt.Files = map[string][]byte{}
	for name, text := range files {
		opt.Files[name] = []byte(text)
	}
	if got := check(t, opt); len(want.Diagnostics) != 1 || len(got.Diagnostics) != 1 {
		t.Errorf("got %v, and %v without an editor, want the failed assertion", got.Diagnostics, want.Diagnostics)
	}
}

func TestCheckNeedsAnAnswer(t *testing.T) {
	for value, want := range map[string]string{"local.f": "warning", "local.n": "error", "local.l": "error", "local.t": ""} {
		r := check(t, snapshot(t, "locals {\nn = null\nl = [1]\nf = false\nt = \"true\"\n}\ncheck \"a\" {\nassert {\ncondition = "+value+"\nerror_message = \"m\"\n}\n}"))
		got := ""
		for _, d := range r.Diagnostics {
			if d.Code == "TFCK_CONDITION" {
				got = d.Severity
			}
		}
		if got != want {
			t.Errorf("%s: %q, want %q", value, got, want)
		}
	}
}

func TestUnfinishedFiles(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"override":          {"main.tf": "variable \"v0\" ", "z_override.tf": "variable \"v0\" {\n type = "},
		"end before start":  {"main.tf": "variable \"v\" {\n sensitive = false(}"},
		"huge alias":        {"main.tf": "provider \"a\" {\n alias = 1e9999999\n}\n"},
		"huge text":         {"main.tf": "variable \"v\" {\n type = string\n default = 1e99999\n}\n"},
		"heredoc in a JSON": {"main.tf.json": `{"locals":{"l":"${<<-EOT\n ${x}%{endfor}\n })}"}}`},
	} {
		r := check(t, Options{Root: languageTree(t, files)})
		if len(r.Diagnostics) == 0 && name != "huge text" {
			t.Errorf("%s: no finding", name)
		}
		for _, d := range r.Diagnostics {
			at := d.Range
			if d.Code == "TFCK_EVAL" || at.EndLine < at.Line || at.EndLine == at.Line && at.EndColumn < at.Column || strings.HasSuffix(at.File, ".json") && at.EndLine > 1 {
				t.Errorf("%s: %+v", name, d)
			}
		}
	}
}

func TestRunReadsItself(t *testing.T) {
	for _, parallel := range []string{"", "parallel = true\n"} {
		root := languageTree(t, map[string]string{
			"main.tf":      "variable \"n\" { default = \"x\" }\noutput \"o\" { value = var.n }\n",
			"a.tftest.hcl": "run \"a\" {\n" + parallel + "variables {\nn = run.a.o\n}\n}\n",
		})
		if r := check(t, Options{Root: root, Cases: true}); r.Errors != 1 {
			t.Errorf("%q: got %v, want an error", parallel, r.Diagnostics)
		}
	}
}

func TestProjectedFieldOfNestedValue(t *testing.T) {
	m := rest2Module(t, Options{})
	for expr, want := range map[string]string{
		"{for k, v in var.m : k => v.outer}":                        "outer.leaf",
		"{for k, v in var.m : k => { leaf = v.a, leaf = v.b }}":     "b",
		"{for k, v in {for k, v in var.m : k => v.in} : k => v.at}": "in.at.leaf",
	} {
		m.current = &decl{block: &hcl.Block{Body: rest2Body(t, "each.tf", "for_each = "+expr)}}
		if name, field, _ := m.projection(valuesExpr(t, "each.value.leaf"), false); name != "m" || field != want {
			t.Errorf("%s: got %q %q, want %q", expr, name, field, want)
		}
	}
}

func TestAliasFromLiteral(t *testing.T) {
	for alias, want := range map[string]string{"true": "ex.true", "\"a\"": "ex.a", "[]": "", "null": ""} {
		if got := configurationRef(&hcl.Block{Labels: []string{"ex"}, Body: rest2Body(t, "main.tf", "alias = "+alias)}); got != want {
			t.Errorf("%s: got %q, want %q", alias, got, want)
		}
	}
}

func TestIteratorNamedResource(t *testing.T) {
	const a = "resource \"terraform_data\" \"a\" {}\n"
	for value, want := range map[string]int{
		"[for resource in [resource.terraform_data.a.id] : resource]":       0,
		"[for resource in [resource.terraform_data.missing.id] : resource]": 1,
		"[for resource in [{ x = { y = 1 } }] : resource.x.y]":              0,
	} {
		if r := check(t, snapshot(t, a+"output \"o\" { value = "+value+" }")); r.Errors != want {
			t.Errorf("%s: got %v, want %d errors", value, r.Diagnostics, want)
		}
	}
}

// Checked with terraform test: a later run waits for the ones above it, unless
// both are parallel and have states of their own.
func TestRunOrder(t *testing.T) {
	const all = "test {\n parallel = true\n}\n"
	run := func(name, reads, settings string) string {
		if reads != "" {
			settings += "\n variables {\n n = run." + reads + ".o\n }"
		}
		return "run \"" + name + "\" {\n" + settings + "\n}\n"
	}
	own := func(key string) string { return "parallel = true\n state_key = \"" + key + "\"" }
	for _, tc := range []struct {
		name, source string
		want         int
	}{
		{"one is parallel", run("a", "b", "") + run("b", "", own("2")), 1},
		{"the other is", run("a", "b", own("1")) + run("b", "", "state_key = \"2\""), 1},
		{"both", run("a", "b", own("1")) + run("b", "", own("2")), 0},
		{"one state", run("a", "b", "parallel = true") + run("b", "", "parallel = true"), 1},
		{"one between that is not", run("a", "c", own("1")) + run("b", "", "state_key = \"3\"") + run("c", "", own("2")), 1},
		{"one between that is", run("a", "c", own("1")) + run("b", "", own("3")) + run("c", "", own("2")), 0},
		{"each other", run("a", "b", own("1")) + run("b", "a", own("2")), 1},
		{"through a state", run("a", "c", own("1")) + run("b", "", own("1")) + run("c", "b", own("2")), 1},
		{"file", all + run("a", "b", "state_key = \"1\"") + run("b", "", "state_key = \"2\""), 0},
		{"file but not one", all + run("a", "b", "state_key = \"1\"") + run("b", "", "parallel = false\n state_key = \"2\""), 1},
	} {
		root := languageTree(t, map[string]string{"main.tf": "variable \"n\" { default = \"x\" }\noutput \"o\" { value = var.n }\n", "a.tftest.hcl": tc.source})
		if r := check(t, Options{Root: root, Cases: true}); r.Errors != tc.want {
			t.Errorf("%s: got %v, want %d errors", tc.name, r.Diagnostics, tc.want)
		}
	}
}

func TestSequentialRuns(t *testing.T) {
	for value, want := range map[string]int{"true": 1, "false": 1} {
		root := languageTree(t, map[string]string{
			"main.tf":      "variable \"n\" { default = \"x\" }\noutput \"o\" { value = var.n }\n",
			"a.tftest.hcl": "run \"a\" {\n parallel = " + value + "\n variables {\n n = run.b.o\n }\n}\nrun \"b\" {\n parallel = " + value + "\n}\n",
		})
		if r := check(t, Options{Root: root, Cases: true}); r.Errors != want {
			t.Errorf("parallel = %s: got %v, want %d errors", value, r.Diagnostics, want)
		}
	}
}

func TestRemoteStateInJSON(t *testing.T) {
	const settings = "\"bucket\": \"b\", \"key\": \"k\""
	root := languageTree(t, map[string]string{
		"a/main.tf.json": `{"terraform": {"backend": {"s3": {` + settings + `}}}, "output": {"id": {"value": 1}}}`,
		"b/main.tf.json": `{"data": {"terraform_remote_state": {"a": {"backend": "s3", "config": {` + settings + `}}}},
			"output": {"good": {"value": "${data.terraform_remote_state.a.outputs.id}"}, "bad": {"value": "${data.terraform_remote_state.a.outputs.idd}"}}}`,
	})
	r, err := CheckRepository(t.Context(), root, []string{"a", "b"}, nil)
	if err != nil || len(r.Diagnostics) != 1 || r.Diagnostics[0].Suggestion != "id" {
		t.Errorf("got %v, %v, want one missing output", r.Diagnostics, err)
	}
}

func TestBaseOfRemovedModule(t *testing.T) {
	base := languageTree(t, map[string]string{"main.tf": "variable \"n\" {}\n"})
	if _, err := Analyze(t.Context(), Options{Root: t.TempDir(), Base: base}); err != nil && strings.Contains(err.Error(), "panic") {
		t.Error(err)
	}
}

func TestReplacementInUnsavedText(t *testing.T) {
	schema := filepath.Join(t.TempDir(), "schema.json")
	if err := os.WriteFile(schema, []byte(`{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/example":{"provider":{"block":{}},"resource_schemas":{"example_db":{"block":{"attributes":{"name":{"type":"string","optional":true}}}}}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	reg, err := provider.Load(schema, "")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"main.tf": "resource \"example_db\" \"a\" { name = \"a\" }\n"}
	facts := provider.SourceFacts{Types: map[string]source.Facts{"registry.terraform.io/hashicorp/example/example_db": {Replace: []string{"name"}}}}
	opt := Options{Root: languageTree(t, files), Base: languageTree(t, files), Provider: reg, Source: facts}
	if r := check(t, opt); len(r.Diagnostics) != 0 {
		t.Error("unchanged:", r.Diagnostics)
	}
	opt.Files = map[string][]byte{"main.tf": []byte(strings.Replace(files["main.tf"], `"a" }`, `"b" }`, 1))}
	if r := check(t, opt); len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "TFCK_REPLACE" {
		t.Error("changed in the editor:", r.Diagnostics)
	}
}

func TestPlainTextInJSON(t *testing.T) {
	const text = `"a ${zone_key} b %{ if x }"`
	for source, want := range map[string]string{
		`{"variable":{"v":{"type":"string","default":` + text + `}}}`:                                 "",
		`{"variable":{"v":{"type":"list(string)","default":[` + text + `]}}}`:                         "",
		`{"variable":{"v":{"type":"map(string)","default":{"k":` + text + `}}}}`:                      "",
		`{"variable":{"v":{"type":"string","description":` + text + `}}}`:                             "",
		`{"variable":{"v":{"type":"string","deprecated":` + text + `}}}`:                              "",
		`{"output":{"o":{"value":1,"description":` + text + `}}}`:                                     "",
		`{"output":{"o":{"value":"${zone_key}"}}}`:                                                    "TFCK_EXPRESSION",
		`{"variable":{"v":{"type":"string","default":"${x}"}},"output":{"o":{"value":"${var.v.y}"}}}`: "TFCK_EXPRESSION",
	} {
		opt := snapshot(t, "")
		opt.Files["main.tf.json"] = []byte(source)
		got := ""
		for _, d := range check(t, opt).Diagnostics {
			if d.Severity == "error" {
				got = d.Code
			}
		}
		if got != want {
			t.Errorf("%s: %q, want %q", source, got, want)
		}
	}
	opt := snapshot(t, "variable \"v\" {\n  type = string\n}\noutput \"o\" {\n  value = var.v\n}\n")
	opt.Files["terraform.tfvars.json"] = []byte(`{"v":` + text + `}`)
	opt.Concrete = true
	if r := check(t, opt); r.Errors != 0 {
		t.Error(r.Diagnostics)
	}
}

func TestNegativeNumberKeepsDigits(t *testing.T) {
	for value, want := range map[string]bool{"-1": false, "-(1)": false, "(-1)": false, "-1.10": true, "-(1.10)": true} {
		opt := snapshot(t, "module \"m\" {\n  source = \"./m\"\n  v      = "+value+"\n}\n")
		opt.Files["m/main.tf"] = []byte("variable \"v\" {\n  type = string\n}\noutput \"v\" {\n  value = var.v\n}\n")
		r := check(t, opt)
		got := false
		for _, d := range r.Diagnostics {
			got = got || strings.Contains(d.Message, "loses digits")
		}
		if got != want {
			t.Errorf("%s: %t, want %t: %+v", value, got, want, r.Diagnostics)
		}
	}
}
