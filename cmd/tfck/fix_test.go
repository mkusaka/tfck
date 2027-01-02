package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/quick"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/builtin"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

func fixFixture(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, source := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

// fixOutput returns the diff or the edits of --fix. With --write it applies
// them, and leaves out what the report finds afterwards.
func fixOutput(root string, flags ...string) (int, string, string) {
	var out, stderr bytes.Buffer
	args := []string{root, "--fix"}
	write, text := slices.Contains(flags, "--write"), !slices.Contains(flags, "json")
	for _, flag := range flags {
		if flag != "--write" {
			args = append(args, flag)
		}
	}
	if !write {
		code := runIn(append(args, "--dry-run"), &out, &stderr)
		return code, out.String(), stderr.String()
	}
	if text {
		args = append(args, "--format", "json")
	}
	code := runIn(args, &out, &stderr)
	if code == 2 {
		return code, "", stderr.String()
	}
	var report struct{ Fixed json.RawMessage }
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		return 2, out.String(), err.Error()
	}
	if text {
		return 0, "", stderr.String()
	}
	if report.Fixed == nil {
		report.Fixed = json.RawMessage("[]")
	}
	return 0, string(report.Fixed) + "\n", stderr.String()
}

func fixRead(t *testing.T, root, file string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, file))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestFixDiff(t *testing.T) {
	root := t.TempDir()
	const source = "locals { item = { name = 1 } }\r\noutput \"result\" { value = [\"😀\", local.item.nmae, local.itme.name] }\r\n"
	fixFixture(t, root, map[string]string{"main.tf": source})
	code, diff, stderr := fixOutput(root)
	var golden strings.Builder
	for _, line := range strings.SplitAfter(strings.ReplaceAll(fixRead(t, "testdata", "fix.diff"), "\r\n", "\n"), "\n") {
		if strings.Contains(line, "locals {") || strings.Contains(line, "output ") {
			line = strings.TrimSuffix(line, "\n") + "\r\n"
		}
		golden.WriteString(line)
	}
	want := golden.String()
	if code != 1 || stderr != "" || diff != want || fixRead(t, root, "main.tf") != source {
		t.Fatalf("exit %d, diff %q, stderr %q", code, diff, stderr)
	}
	code, out, stderr := fixOutput(root, "--format", "json")
	var edits []struct {
		File, Replacement, Code, Safety string
		ID                              string `json:"diagnostic_id"`
		Range                           analysis.Location
	}
	if code != 1 || stderr != "" || json.Unmarshal([]byte(out), &edits) != nil || len(edits) != 2 {
		t.Fatalf("exit %d, edits %s, stderr %s", code, out, stderr)
	}
	for i, e := range edits {
		if e.File != "main.tf" || e.Safety != "safe" || len(e.ID) != 24 || e.Range.Line != 2 || e.Range.EndLine != 2 || e.Range.Column != []int{44, 56}[i] || e.Range.EndColumn != e.Range.Column+4 || e.Code != []string{"TFCK_EXPRESSION", "TFCK_REFERENCE"}[i] || e.Replacement != []string{"name", "item"}[i] {
			t.Fatal(e)
		}
	}
	if code, out, stderr := fixOutput(root, "--write"); code != 0 || out != "" || stderr != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, stderr)
	}
	if got := fixRead(t, root, "main.tf"); got != strings.NewReplacer("nmae", "name", "itme", "item").Replace(source) {
		t.Fatalf("changed unrelated bytes: %q", got)
	}
	if code, out, stderr := fixOutput(root, "--format", "json"); code != 0 || out != "[]\n" || stderr != "" {
		t.Fatalf("second run: %d %q %q", code, out, stderr)
	}
}

func TestFixEffectiveOverride(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"z-base.tf":             `module "child" { source = "./unused" }`,
		"a_override.tf":         `module "child" { source = "./effective" }`,
		"effective/main.tf":     `resource "terraform_data" "example" { input = 1 }`,
		"effective/override.tf": `resource "terraform_data" "example" { inpt = 2 }`,
		"unused/main.tf":        `output "unused" { value = var.not_declared }`,
	}
	fixFixture(t, root, files)
	if code, out, stderr := fixOutput(root, "--write"); code != 0 || out != "" || stderr != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, stderr)
	}
	files["effective/override.tf"] = strings.Replace(files["effective/override.tf"], "inpt", "input", 1)
	for name, want := range files {
		if got := fixRead(t, root, name); got != want {
			t.Fatalf("unexpected edit in %s: %s", name, got)
		}
	}
}

func TestFixLanguageNames(t *testing.T) {
	root := t.TempDir()
	const source = `variable "input" {
  sensitiv = true
  validaton {
    condition = var.input != null
    error_message = "invalid"
  }
  validation {
    condition = var.input != null
    error_mesage = "invalid"
  }
}
terraform {
  required_providers {
    terraform = { "sorce" = "terraform.io/builtin/terraform" }
  }
}
`
	fixFixture(t, root, map[string]string{"main.tf": source})
	if code, out, stderr := fixOutput(root, "--write"); code != 0 || out != "" || stderr != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, stderr)
	}
	want := strings.NewReplacer("sensitiv =", "sensitive =", "validaton", "validation", "error_mesage", "error_message", "sorce", "source").Replace(source)
	if got := fixRead(t, root, "main.tf"); got != want {
		t.Fatalf("wanted only the names replaced, got:\n%s", got)
	}
}

func TestFixOptionsAndFailure(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{
		"main.tf": `variable "item" { type = object({ name = number }) }
output "result" { value = var.item.nmae }
resource "fixture_probe" "example" { vaule = true }
`,
		"values.tfvars": `item = { name = 1 }`,
		"catalog.json":  `{"version":1,"resources":{}}`,
	})
	flags := []string{root, "--offline", "--mode", "concrete", "--var-file", "values.tfvars",
		"--profile", "strict", "--schema", "testdata/acceptance/schema.json", "--catalog", filepath.Join(root, "catalog.json"),
		"--fail-on", "warn", "--require-complete", "--format", "json"}
	var out, stderr bytes.Buffer
	var report analysis.Report
	if code := runIn(flags, &out, &stderr); code != 1 || stderr.Len() != 0 || json.Unmarshal(out.Bytes(), &report) != nil || report.Errors != 2 {
		t.Fatalf("diagnose exit %d: %s %s", code, out.String(), stderr.String())
	}
	out.Reset()
	var edits []map[string]json.RawMessage
	if code := runIn(append(flags, "--fix", "--dry-run"), &out, &stderr); code != 1 || stderr.Len() != 0 || json.Unmarshal(out.Bytes(), &edits) != nil || len(edits) != 2 {
		t.Fatalf("fix exit %d: %s %s", code, out.String(), stderr.String())
	}
	for i, edit := range edits {
		d := report.Diagnostics[i]
		id, _ := json.Marshal(d.ID)
		code, _ := json.Marshal(d.Code)
		if len(edit) != 6 || string(edit["file"]) != `"main.tf"` || string(edit["diagnostic_id"]) != string(id) || string(edit["code"]) != string(code) ||
			string(edit["safety"]) != `"safe"` || string(edit["replacement"]) != []string{`"name"`, `"value"`}[i] {
			t.Fatal("unexpected JSON edit:", out.String())
		}
		var r map[string]int
		if json.Unmarshal(edit["range"], &r) != nil || len(r) != 4 || r["line"] != i+2 || r["end_line"] != i+2 || r["column"] <= 0 || r["end_column"]-r["column"] != []int{4, 5}[i] {
			t.Fatal("unexpected JSON range:", r)
		}
	}
	if code, out, stderr := fixOutput(root, "--var-file", "missing.tfvars", "--format", "json"); code != 2 || out != "" || stderr == "" {
		t.Fatalf("missing input must fail with exit 2 and no JSON: %d %q %q", code, out, stderr)
	}
}

func TestFixNames(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{
		"main.tf": `variable "obj" { type = object({ name = string }) }
variable "labels" { type = map(string) }
variable "ambiguous" { type = object({ name = string, tame = string }) }
locals {
  hidden_try = try(var.obj.nmae, "fallback")
  hidden_can = can(var.obj["nmae"])
  hidden_lookup = lookup(var.obj, "nmae", "fallback")
  dynamic = lookup(var.labels, "nmae", "fallback")
  uneven = [for each in [{ name = 1 }, { name = 2, nmae = 3 }] : each.nmae]
  tied = can(var.ambiguous.lame)
  argument = true
}
resource "fixture_probe" "nested" {
  setting { vaule = local.argument }
}
resource "terraform_data" "example" { inpt = sensitive("source_only_marker") }
output "ref" { value = terraform_dta.example.id }
module "first" {
  source = "./child"
  settings = { nmae = "one" }
}
module "second" {
  source = "./child"
  settings = { name = "two", nmae = "discarded" }
}
`,
		"child/main.tf": `variable "settings" { type = object({ name = optional(string) }) }
output "result" { value = var.settings.nmae }
`,
	})
	baseline, err := analysis.Analyze(t.Context(), analysis.Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	for _, d := range baseline.Diagnostics {
		if d.Range.File == "child/main.tf" && d.Code == "TFCK_EXPRESSION" {
			calls++
		}
	}
	if calls != 2 {
		t.Fatalf("expected the child typo to be diagnosed at both calls, got %d findings", calls)
	}
	code, out, stderr := fixOutput(root, "--format", "json", "--write", "--offline", "--schema", "testdata/acceptance/schema.json")
	if code != 0 || strings.Contains(out+stderr, "source_only_marker") || strings.Count(out, `"file":"child/main.tf"`) != 1 {
		t.Fatalf("exit %d, stdout %s, stderr %s", code, out, stderr)
	}
	got := fixRead(t, root, "main.tf")
	for _, tc := range []struct{ name, text string }{
		{"hidden try attribute", `try(var.obj.name,`},
		{"hidden can index", `can(var.obj["name"])`},
		{"hidden lookup key", `lookup(var.obj, "name",`},
		{"leave open map alone", `lookup(var.labels, "nmae",`},
		{"leave heterogeneous loop alone", `: each.nmae]`},
		{"leave tied spelling alone", `can(var.ambiguous.lame)`},
		{"nested provider argument", `setting { value = local.argument }`},
		{"top-level provider argument", `input = sensitive(`},
		{"qualified declaration reference", `terraform_data.example.id`},
		{"discarded module object key", `{ name = "one" }`},
		{"do not overwrite a valid key", `{ name = "two", nmae = "discarded" }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(got, tc.text) {
				t.Error("missing", tc.text)
			}
		})
	}
	if !strings.Contains(fixRead(t, root, "child/main.tf"), `var.settings.name`) {
		t.Fatal("child was not fixed")
	}
}

func TestFixProviderArgumentLocations(t *testing.T) {
	root := t.TempDir()
	const source = `resource "fixture_probe" "example" {
  vaule = true
  setting { vaule = false }
  setting { value = true }
  dynamic "setting" {
    for_each = [true]
    content { vaule = setting.value }
  }
}
`
	fixFixture(t, root, map[string]string{"main.tf": source})
	code, out, stderr := fixOutput(root, "--schema", "testdata/acceptance/schema.json", "--format", "json", "--write")
	if code != 0 || stderr != "" || strings.Count(out, `"code":"TFCK-V001"`) != 3 {
		t.Fatalf("expected three precise argument fixes: exit %d, edits %s, stderr %s", code, out, stderr)
	}
	if got := fixRead(t, root, "main.tf"); got != strings.ReplaceAll(source, "vaule =", "value =") {
		t.Fatalf("changed the wrong argument or block:\n%s", got)
	}
}

func TestFixDynamicIteratorTypes(t *testing.T) {
	root := t.TempDir()
	const source = `variable "n" { type = map(object({ cidr = string, children = map(object({ label = string })) })) }
resource "fixture_rules" "example" {
  dynamic "ingress" {
    for_each = var.n
    labels = [ingress.value.cidrr]
    content {
      default_name = ingress.value.cidrr
      dynamic "child" {
        iterator = entry
        for_each = ingress.value.children
        content {
          custom_name = entry.value.lable
          hidden = try(entry.value.lable, "fallback")
          outer = can(ingress.value.cidrr)
        }
      }
      dynamic "child" {
        iterator = ingress
        for_each = ingress.value.children
        content { shadowed = ingress.value.lable }
      }
      dynamic "child" {
        iterator = var
        for_each = ingress.value.children
        content { shadowed_root = var.value.lable }
      }
      sibling = ingress.value.cidrr
    }
  }
  dynamic "heterogeneous" {
    for_each = [{ label = "first" }, { lable = "second" }]
    content { leave_alone = can(heterogeneous.value.lable) }
  }
}
resource "fixture_rules" "shadow_each" {
  for_each = var.n
  dynamic "child" {
    iterator = each
    for_each = each.value.children
    content { shadowed_each = each.value.lable }
  }
}
`
	fixFixture(t, root, map[string]string{"main.tf": source})
	code, out, stderr := fixOutput(root, "--format", "json", "--write")
	if code != 0 || stderr != "" || strings.Count(out, `"code":"TFCK_EXPRESSION"`) != 7 || strings.Count(out, `"code":"TFCK_HIDDEN_ATTRIBUTE"`) != 2 {
		t.Fatalf("expected exact dynamic iterator fixes: exit %d, edits %s, stderr %s", code, out, stderr)
	}
	want := strings.NewReplacer("ingress.value.cidrr", "ingress.value.cidr", "entry.value.lable", "entry.value.label",
		"ingress.value.lable", "ingress.value.label", "var.value.lable", "var.value.label", "each.value.lable", "each.value.label").Replace(source)
	if got := fixRead(t, root, "main.tf"); got != want {
		t.Fatalf("incorrect iterator fixes:\n%s", got)
	}
}

func TestFixPrivacy(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{
		"main.tf": `variable "private" {
  type = string
  sensitive = true
}
variable "transient" {
  type = string
  ephemeral = true
}
locals {
  item = { name = 1 }
  samples = [var.private, var.transient, sensitive("inline_source_marker")]
  repaired = local.item.nmae
  rejected = upper(local.itme)
}
`,
		"sample.tfvars": `private = "private_input_marker"
transient = "transient_input_marker"
`,
	})
	for _, format := range []string{"text", "json"} {
		code, out, stderr := fixOutput(root, "--format", format, "--var-file", "sample.tfvars")
		if code != 1 || !strings.Contains(stderr, "skipped fix") {
			t.Fatalf("format %s: exit %d, expected one verified fix and one rejection", format, code)
		}
		for _, marker := range []string{"private_input_marker", "transient_input_marker"} {
			if strings.Contains(out+stderr, marker) {
				t.Fatalf("format %s exposed an evaluated input value", format)
			}
		}
		if strings.Contains(stderr, "inline_source_marker") {
			t.Fatal("a verification message exposed a source value")
		}
		if format == "json" && strings.Contains(out, "inline_source_marker") || format == "text" && strings.Count(out, "inline_source_marker") != 1 {
			t.Fatalf("format %s should show the source value only on the diff context line", format)
		}
		for line := range strings.SplitSeq(out, "\n") {
			if strings.Contains(line, "inline_source_marker") && !strings.HasPrefix(line, "   samples = ") {
				t.Fatal("inline value outside its source line")
			}
		}
	}
}

func TestFixLeavesIntent(t *testing.T) {
	root := t.TempDir()
	const source = `variable "duration" {
  type = number
  nullable = false
  default = 3
  validation {
    condition = var.duration >= 0 && var.duration <= 20 && floor(var.duration) == var.duration
    error_message = "Use a whole number."
  }
}
resource "terraform_data" "example" { input = var.duration }
`
	fixFixture(t, root, map[string]string{
		"main.tf":      source,
		"catalog.json": `{"version":1,"resources":{"terraform_data":{"input":[{"kind":"integer_range","min":0,"max":10}]}}}`,
	})
	catalog := filepath.Join(root, "catalog.json")
	var diagnostics, messages bytes.Buffer
	runIn([]string{root, "--catalog", catalog, "--level", "info"}, &diagnostics, &messages)
	for _, code := range []string{"TFCK_DEFAULT_NON_NULL", "TFCK_RANGE"} {
		if !strings.Contains(diagnostics.String(), code) {
			t.Fatalf("fixture must exercise %s: %s", code, diagnostics.String())
		}
	}
	code, out, stderr := fixOutput(root, "--profile", "strict", "--unsafe", "--write", "--catalog", catalog, "--format", "json")
	if code != 0 || out != "[]\n" || stderr != "" || fixRead(t, root, "main.tf") != source {
		t.Fatalf("exit %d, edits %q, stderr %q", code, out, stderr)
	}
}

func TestFixSuppression(t *testing.T) {
	root := t.TempDir()
	const text = `output "result" { value = ({ name = 1 }).nmae }`
	fixFixture(t, root, map[string]string{"main.tf": text})
	r, err := analysis.Analyze(t.Context(), analysis.Options{Root: root})
	if err != nil || len(r.Diagnostics) != 1 {
		t.Fatal(r.Diagnostics, err)
	}
	waiver := "waiver.json"
	fixFixture(t, root, map[string]string{waiver: fmt.Sprintf(`{"%s":"Reviewed for this example"}`, r.Diagnostics[0].ID)})
	code, out, stderr := fixOutput(root, "--write", "--format", "json", "--suppress", filepath.Join(root, waiver))
	if code != 0 || out != "[]\n" || stderr != "" || fixRead(t, root, "main.tf") != text {
		t.Fatalf("exit %d, stdout %s, stderr %s", code, out, stderr)
	}
}

func TestFixVerification(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{"main.tf": `locals { item = { name = "ok" } }
output "wrong" { value = [upper(local.itme), local.item.nmae] }
output "without_suggestion" { value = var.entirely_unrelated }
`})
	code, out, stderr := fixOutput(root, "--write", "--format", "json")
	if code != 0 || strings.Count(out, `"safety":"safe"`) != 1 || !strings.Contains(stderr, "TFCK_REFERENCE") || !strings.Contains(stderr, "new error") || !strings.Contains(fixRead(t, root, "main.tf"), "upper(local.itme), local.item.name") {
		t.Fatalf("exit %d, stdout %s, stderr %s", code, out, stderr)
	}
}

// The module alone gives no hint that a caller relies on the misspelled name.
func TestFixKeepsCallers(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{
		"app/main.tf": `locals { item = { name = "a" } }
output "name" { value = local.item.nmae }
`,
		"live/main.tf": `module "app" { source = "../app" }
output "name" { value = tonumber(module.app.name) }
`,
		"other/main.tf": `module "app" { source = "../app" }
output "name" { value = upper(module.app.name) }
`,
	})
	plan := func(files ...string) (string, string) {
		for _, name := range files {
			if err := os.RemoveAll(filepath.Join(root, name)); err != nil {
				t.Fatal(err)
			}
		}
		t.Chdir(root)
		var out, errout bytes.Buffer
		run([]string{"app", "--fix", "--dry-run", "--format", "json", "--offline"}, &out, &errout)
		return out.String(), errout.String()
	}
	if out, errout := plan(); strings.Contains(out, "replacement") || !strings.Contains(errout, "causes an error in") {
		t.Errorf("a repair that breaks a caller: %s, %s", out, errout)
	}
	var report bytes.Buffer
	run([]string{"app", "--format", "json", "--offline"}, &report, new(bytes.Buffer))
	if out := report.String(); !strings.Contains(out, `"fix_skipped":"it causes an error in live, which calls this module"`) || strings.Contains(out, `"fix":`) {
		t.Errorf("the reason is missing: %s", out)
	}
	if err := os.WriteFile(filepath.Join(root, "live/main.tf"), []byte(`module "app" { source = "../app" }
variable "numeric" {
  type     = bool
  nullable = false
}
output "name" { value = var.numeric ? tonumber(module.app.name) : 0 }
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, errout := plan(); strings.Contains(out, "replacement") || !strings.Contains(errout, "causes an error in") {
		t.Errorf("a repair that breaks a caller for one input: %s, %s", out, errout)
	}
	if out, errout := plan("live"); !strings.Contains(out, `"replacement":"name"`) {
		t.Errorf("a repair that suits the caller: %s, %s", out, errout)
	}
}

func TestFixRevealedNameChain(t *testing.T) {
	for _, tc := range []struct {
		name, source, child string
		want                int
	}{
		{"for_each", `variable "servers" { type = map(object({ name = string, port = number })) }
resource "terraform_data" "web" {
  for_each = var.serverz
  input    = each.value.prot
}
`, "", 2},
		{"three edits on one line", `locals { config = { nested = { port = 1 } } }
output "result" { value = local.confg.nsted.prot }
`, "", 3},
		{"child without instances", `locals { config = { replicas = 1 } }
module "worker" {
  source = "./child"
  count = try(local.config.replicaz, 0)
}
`, `locals { item = { port = 1 } }
output "result" { value = local.item.prot }
`, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			files := map[string]string{"main.tf": tc.source}
			if tc.child != "" {
				files["child/main.tf"] = tc.child
			}
			fixFixture(t, root, files)
			opt := analysis.Options{Root: root, FixSources: true}
			before, err := analysis.Analyze(t.Context(), opt)
			if err != nil || tc.child == "" && before.Errors != 1 ||
				tc.child != "" && len(before.Diagnostics) != 2 {
				t.Fatalf("unexpected findings before the repair: %+v, %v", before.Diagnostics, err)
			}
			code, out, stderr := fixOutput(root, "--write", "--format", "json")
			if code != 0 || stderr != "" || strings.Count(out, `"safety":"safe"`) != tc.want {
				t.Fatalf("expected the whole chain: exit %d, edits %s, stderr %s", code, out, stderr)
			}
			after, err := analysis.Analyze(t.Context(), opt)
			if err != nil || after.Errors != 0 {
				t.Fatalf("remaining errors: %+v, %v", after.Diagnostics, err)
			}
			if code, out, stderr := fixOutput(root); code != 0 || out != "" || stderr != "" {
				t.Fatalf("second run: exit %d, stdout %q, stderr %q", code, out, stderr)
			}
		})
	}
}

func TestFixReportsUnrepairableRevealedErrorOnce(t *testing.T) {
	root := t.TempDir()
	const source = `locals { config = { nested = { port = 1 }, port = 2 } }
output "result" { value = [local.config.prt, local.confg.nsted.unrelated] }
`
	fixFixture(t, root, map[string]string{"main.tf": source})
	kept := strings.Replace(source, "local.config.prt", "local.config.port", 1)
	patched := strings.Replace(kept, "local.confg.nsted", "local.config.nested", 1)
	report, err := analysis.Analyze(t.Context(), analysis.Options{Root: root, Files: map[string][]byte{"main.tf": []byte(patched)}})
	if err != nil || report.Errors != 1 || report.Diagnostics[0].Suggestion != "" {
		t.Fatalf("unexpected tentative findings: %+v, %v", report.Diagnostics, err)
	}
	d := report.Diagnostics[0]
	want := fmt.Sprintf("main.tf:%d:%d [%s]", d.Range.Line, d.Range.Column, d.Code)
	code, out, stderr := fixOutput(root, "--write", "--format", "json")
	if code != 0 || strings.Count(out, `"safety":"safe"`) != 1 || strings.Count(stderr, "skipped fix:") != 1 || !strings.Contains(stderr, want) || strings.Contains(stderr, "unrelated") {
		t.Fatalf("expected one redacted note pointing to the revealed error: exit %d, edits %s, stderr %s", code, out, stderr)
	}
	if got := fixRead(t, root, "main.tf"); got != kept {
		t.Fatalf("modified a rejected edit: %s", got)
	}
}

func TestFixDropsSmallestOffendingEdit(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{
		"main.tf": `module "example" {
  source = "./child"
  item = { nme = 1, namnez = 2 }
}
`,
		"child/main.tf": `variable "item" { type = object({ name = optional(number) }) }`,
	})
	// Each repair works alone; together they introduce a new strict-mode error.
	code, out, stderr := fixOutput(root, "--profile", "strict", "--write", "--format", "json")
	if code != 0 || strings.Count(out, `"safety":"safe"`) != 1 || !strings.Contains(stderr, "main.tf:3:12 [TFCK_EXTRA] skipped fix:") ||
		!strings.Contains(fixRead(t, root, "main.tf"), `{ nme = 1, name = 2 }`) {
		t.Fatalf("expected to drop the smaller edit and keep the larger: %d %q %q", code, out, stderr)
	}
}

func TestFixUnsafe(t *testing.T) {
	root := t.TempDir()
	const source = `variable "items" { type = list(string) }
variable "flag" { type = bool }
variable "alternative" { type = object({ name = string }) }
locals {
  try_later = try(tonumber("no"), "yes", "unused")
  try_input = try(var.alternative.name, "yes", "unused")
  try_first = try("yes", "unused")
  try_null = try(null, "unused")
  lookup = lookup({ key = "yes" }, "key", "unused")
  lookup_null = lookup({ key = null }, "key", "unused")
  null_branch = null == null ? "yes" : "unused"
  null_unary = null == null ? -1 : 0
  null_false = null != null ? "unused" : "yes"
  words = tolist(["yes"])
  conversion = tolist(local.words)
  possibly_marked = tolist(var.items)
  primitive = tostring("yes")
  duplicate = { key = "unused", key = "yes" }
  marked_duplicate = { key = sensitive("marked"), key = "yes" }
  marked_lookup = lookup({ key = "yes" }, "key", sensitive("marked"))
  mixed_branches = null == null ? 1 : "unused"
  unknown_condition = var.flag ? 12 : "unused"
  comment = tostring(/* retain */ "yes")
}
resource "terraform_data" "example" { count = "1" }
`
	fixFixture(t, root, map[string]string{"main.tf": source})
	if code, out, stderr := fixOutput(root, "--profile", "strict"); code != 0 || out != "" || stderr != "" {
		t.Fatalf("unsafe fixes are opt-in: %d %q %q", code, out, stderr)
	}
	code, out, stderr := fixOutput(root, "--profile", "strict", "--unsafe", "--format", "json", "--write")
	if code != 0 || stderr != "" || strings.Contains(out, "marked") || strings.Contains(out, `"safety":"safe"`) {
		t.Fatalf("exit %d, stdout %s, stderr %s", code, out, stderr)
	}
	for _, rule := range []string{"TFCK_TRY", "TFCK_LOOKUP", "TFCK_NULL_BRANCH", "TFCK_CONVERSION", "TFCK_DUPLICATE_KEY", "TFCK_COERCE"} {
		if !strings.Contains(out, rule) {
			t.Error("missing", rule, out)
		}
	}
	got := fixRead(t, root, "main.tf")
	object := cty.Object(map[string]cty.Type{"name": cty.String})
	for _, flag := range []cty.Value{cty.True, cty.False, cty.UnknownVal(cty.Bool), cty.UnknownVal(cty.Bool).Mark("ephemeral")} {
		for _, alternative := range []cty.Value{
			cty.NullVal(object), cty.UnknownVal(object), cty.ObjectVal(map[string]cty.Value{"name": cty.StringVal("first").Mark("sensitive")}),
		} {
			beforeValues := evaluateFixFixture(t, root, source, flag, alternative)
			afterValues := evaluateFixFixture(t, root, got, flag, alternative)
			for key, value := range beforeValues {
				if !value.RawEquals(afterValues[key]) {
					t.Errorf("rewrite changed the value, type or marks of %s", key)
				}
			}
		}
	}
	for _, tc := range []struct{ name, text string }{
		{"try keeps preceding attempts", `try(tonumber("no"), "yes")`},
		{"try keeps earlier input-dependent value", `try(var.alternative.name, "yes")`},
		{"try first literal wins", `try_first = "yes"`},
		{"try returns null without fallback", `try_null = null`},
		{"lookup returns existing object value", `lookup = ({ key = "yes" })["key"]`},
		{"lookup keeps existing null", `lookup_null = ({ key = null })["key"]`},
		{"null test picks equal-type branch", `null_branch = "yes"`},
		{"null rewrite groups unary result", `null_unary = (-1)`},
		{"null test can pick the false arm", `null_false = "yes"`},
		{"identity collection conversion", `conversion = local.words`},
		{"potentially marked collection unchanged", `possibly_marked = tolist(var.items)`},
		{"identity primitive conversion", `primitive = "yes"`},
		{"duplicate keeps last value", `duplicate = { key = "yes" }`},
		{"marked overwritten value unchanged", `marked_duplicate = { key = sensitive("marked"), key = "yes" }`},
		{"eager marked lookup fallback unchanged", `marked_lookup = lookup({ key = "yes" }, "key", sensitive("marked"))`},
		{"mixed conditional keeps both arms and explicit type", `mixed_branches = null == null ? tostring(1) : "unused"`},
		{"unknown marked condition keeps result type and marks", `unknown_condition = var.flag ? tostring(12) : "unused"`},
		{"comments preserved", `comment = tostring(/* retain */ "yes")`},
		{"explicit count conversion", `count = tonumber("1")`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(got, tc.text) {
				t.Errorf("missing %q in %s", tc.text, got)
			}
		})
	}
}

// Compare the values as Terraform consumes them, including count's conversion.
func evaluateFixFixture(t *testing.T, root, source string, flag, alternative cty.Value) map[string]cty.Value {
	t.Helper()
	file, ds := hclsyntax.ParseConfig([]byte(source), "main.tf", hcl.InitialPos)
	if ds.HasErrors() {
		t.Fatal("unsafe fixture no longer parses")
	}
	ctx := &hcl.EvalContext{Functions: builtin.Scope(root), Variables: map[string]cty.Value{
		"local": cty.ObjectVal(map[string]cty.Value{"words": cty.ListVal([]cty.Value{cty.StringVal("yes")})}),
		"var": cty.ObjectVal(map[string]cty.Value{
			"items":       cty.ListVal([]cty.Value{cty.StringVal("example").Mark("sensitive")}),
			"flag":        flag,
			"alternative": alternative,
		}),
	}}
	values := map[string]cty.Value{}
	for _, b := range file.Body.(*hclsyntax.Body).Blocks {
		for name, a := range b.Body.Attributes {
			if b.Type != "locals" && (b.Type != "resource" || name != "count") {
				continue
			}
			v, ds := a.Expr.Value(ctx)
			if ds.HasErrors() {
				t.Fatalf("unsafe fixture did not evaluate %s", name)
			}
			if b.Type == "resource" {
				var err error
				if v, err = convert.Convert(v, cty.Number); err != nil {
					t.Fatal("unsafe fixture count did not convert")
				}
			}
			values[name] = v
		}
	}
	return values
}

func TestFixLeavesConditionalCoercionFromOneInput(t *testing.T) {
	root := t.TempDir()
	const source = `variable "alternative" { type = any }
output "result" { value = true ? 1 : var.alternative }
`
	fixFixture(t, root, map[string]string{"main.tf": source, "sample.tfvars": `alternative = "sample"`})
	args := []string{"--profile", "strict", "--var-file", "sample.tfvars"}
	var findings, stderr bytes.Buffer
	runIn(append([]string{root}, args...), &findings, &stderr)
	if !strings.Contains(findings.String(), "TFCK_COERCE") {
		t.Fatal("fixture must report the conditional coercion for the selected input")
	}
	code, out, messages := fixOutput(root, append(args, "--unsafe", "--write", "--format", "json")...)
	if code != 0 || out != "[]\n" || messages != "" || fixRead(t, root, "main.tf") != source {
		t.Fatalf("conversion inferred from one concrete input is not universal: %d %q %q", code, out, messages)
	}
}

func TestFixRounds(t *testing.T) {
	root := t.TempDir()
	const source = "locals {\n  answer = lookup({ name = \"yes\" }, \"nmae\", \"no\")\n}"
	fixFixture(t, root, map[string]string{"main.tf": source})
	code, diff, stderr := fixOutput(root, "--unsafe")
	if want := strings.ReplaceAll(fixRead(t, "testdata", "fix-rounds.diff"), "\r\n", "\n"); code != 1 || stderr != "" || diff != want {
		t.Fatalf("exit %d, diff %q, stderr %q", code, diff, stderr)
	}
	code, out, stderr := fixOutput(root, "--unsafe", "--write", "--format", "json")
	if code != 0 || stderr != "" || strings.Count(out, `"safety":"safe"`) != 1 || strings.Count(out, `"safety":"unsafe"`) != 3 {
		t.Fatalf("exit %d, edits %q, stderr %q", code, out, stderr)
	}
	if code, out, stderr := fixOutput(root, "--unsafe"); code != 0 || out != "" || stderr != "" {
		t.Fatalf("second run: %d %q %q", code, out, stderr)
	}
}

func TestFixExcludedSources(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "root")
	const typo = `output "result" { value = ({ name = 1 }).nmae }`
	files := map[string]string{
		"variables.tf": `variable "config" { type = object({ name = optional(string) }) }
locals { known = 1 }
module "cached" { source = "./.terraform/modules/cached" }
module "installed" { source = "example.invalid/test/component/local" }
module "linked" { source = "./linked" }
`,
		".terraform/modules/modules.json":   `{"Modules":[{"Key":"installed","Source":"example.invalid/test/component/local","Dir":"downloaded"}]}`,
		".terraform/modules/cached/main.tf": typo,
		"downloaded/main.tf":                typo,
		"main.tf.json":                      `{"output":{"json":{"value":"${local.knwon}"}}}`,
		"values.tfvars":                     `config = { nmae = "sample" }`,
		".terraform.lock.hcl":               "# Kept as written.\n",
	}
	fixFixture(t, root, files)
	fixFixture(t, parent, map[string]string{"outside/main.tf": typo})
	outside := filepath.Join(parent, "outside")
	if err := os.Symlink(outside, filepath.Join(root, "linked")); err == nil {
		if err := os.Symlink(filepath.Join(outside, "main.tf"), filepath.Join(root, "linked.tf")); err != nil {
			t.Fatal(err)
		}
	}
	baseline, err := analysis.Analyze(t.Context(), analysis.Options{Root: root, Concrete: true, Strict: true, Vars: []string{"values.tfvars"}})
	if err != nil {
		t.Fatal(err)
	}
	repairable := map[string]bool{}
	for _, d := range baseline.Diagnostics {
		repairable[d.Range.File] = repairable[d.Range.File] || d.Suggestion != ""
	}
	for _, file := range []string{".terraform/modules/cached/main.tf", "downloaded/main.tf", "main.tf.json", "values.tfvars"} {
		if !repairable[file] {
			t.Fatalf("fixture did not produce a suggestion in %s", file)
		}
	}
	code, out, stderr := fixOutput(root, "--write", "--profile", "strict", "--var-file", "values.tfvars", "--format", "json")
	if code != 0 || out != "[]\n" || stderr != "" {
		t.Fatalf("exit %d, edits %q, stderr %q", code, out, stderr)
	}
	for file, want := range files {
		t.Run(file, func(t *testing.T) {
			if fixRead(t, root, file) != want {
				t.Error("wrote excluded source", file)
			}
		})
	}
	if fixRead(t, outside, "main.tf") != typo {
		t.Fatal("wrote outside the root")
	}
}

func TestFixWriteReadOnly(t *testing.T) {
	root := t.TempDir()
	const text = `output "result" { value = ({ name = 1 }).nmae }`
	writable := strings.Replace(text, `"result"`, `"other"`, 1)
	fixFixture(t, root, map[string]string{"a.tf": writable, "main.tf": text})
	path := filepath.Join(root, "main.tf")
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := fixOutput(root); code != 1 {
		t.Fatal("expected preview")
	}
	if code, _, stderr := fixOutput(root, "--write"); code != 2 || stderr == "" || fixRead(t, root, "main.tf") != text || fixRead(t, root, "a.tf") != writable {
		t.Fatalf("exit %d, stderr %s", code, stderr)
	}
}

func TestFixProperty(t *testing.T) {
	root := t.TempDir()
	check := func(values []uint8) bool {
		var src strings.Builder
		src.WriteString("locals { spec = { name = 1 } }\n")
		for i, v := range values {
			fmt.Fprintf(&src, "output \"value_%d\" { value = %s }\n", i, []string{"local.spec.nmae", "local.sep.name", "local.spec.name", "upper(local.sep)", "local.spec.unrelated", `try(local.spec.nmae, "x")`}[v%6])
		}
		fixFixture(t, root, map[string]string{"main.tf": src.String()})
		opt := analysis.Options{Root: root}
		before, err := analysis.Analyze(t.Context(), opt)
		if err != nil {
			t.Fatal(err)
		}
		if status, _, stderr := fixOutput(root, "--write"); status != 0 {
			t.Fatal(stderr)
		}
		_, syntax := hclsyntax.ParseConfig([]byte(fixRead(t, root, "main.tf")), "main.tf", hcl.InitialPos)
		after, err := analysis.Analyze(t.Context(), opt)
		return err == nil && !syntax.HasErrors() && after.Errors <= before.Errors
	}
	if err := quick.Check(check, &quick.Config{MaxCount: 35}); err != nil {
		t.Fatal(err)
	}
}
