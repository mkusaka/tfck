package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/analysis"
)

func TestInlineSuppression(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{"main.tf": `locals { good = { name = 1 } }
# tfck:ignore TFCK_REFERENCE,TFCK_TRY internal-waiver-reason

/* a comment
   on two lines */
output "absent" { value = var.undeclared }
output "misspelled" { value = local.good.nmae } // tfck:ignore TFCK_EXPRESSION
locals { noop = try(null) } /* tfck:ignore TFCK_TRY */
`})
	call := func(format string) string {
		t.Helper()
		var out, stderr bytes.Buffer
		if code := runIn([]string{root, "--format", format, "--fail-on", "warn"}, &out, &stderr); code != 0 || stderr.Len() != 0 || strings.Contains(out.String(), "internal-waiver-reason") {
			t.Fatalf("exit %d: %s %s", code, &out, &stderr)
		}
		return out.String()
	}
	var report analysis.Report
	if raw := call("json"); json.Unmarshal([]byte(raw), &report) != nil || report.Errors != 0 || len(report.Diagnostics) != 0 || len(report.Suppressed) != 3 {
		t.Fatal(raw)
	}
	if raw := call("text"); !strings.Contains(raw, "0 errors, 0 deferred, 3 suppressed") || strings.Contains(raw, "TFCK_") {
		t.Fatal(raw)
	}
	var sarifReport struct {
		Runs []struct {
			Results []struct {
				RuleID       string
				Suppressions []struct{ Kind string }
			}
		}
	}
	if raw := call("sarif"); json.Unmarshal([]byte(raw), &sarifReport) != nil || len(sarifReport.Runs) != 1 || len(sarifReport.Runs[0].Results) != 3 {
		t.Fatal(raw)
	}
	for _, result := range sarifReport.Runs[0].Results {
		if result.RuleID == "TFCK_IGNORE" || len(result.Suppressions) != 1 || result.Suppressions[0].Kind != "inSource" {
			t.Fatal(result)
		}
	}
	if code, out, stderr := fixOutput(root, "--write", "--unsafe", "--format", "json"); code != 0 || out != "[]\n" || stderr != "" {
		t.Fatal(code, out, stderr)
	}
}

func TestInlineScopeSuppression(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{"main.tf": `resource "terraform_data" "item" {
  provisioner "local-exec" {
    command = [] # tfck:ignore TFCK_PROVISIONER
    connection { host = [] } # tfck:ignore TFCK_CONNECTION
  }
}
moved {
  from = terraform_data.item # tfck:ignore TFCK_MOVED
  to = terraform_data.new
}
removed { from = terraform_data.item } # tfck:ignore TFCK_REMOVED
import {
  to = terraform_data.absent # tfck:ignore TFCK_IMPORT
  id = "example"
}
locals { stale = 1 } # tfck:ignore TFCK_MOVED,TFCK_REMOVED,TFCK_IMPORT,TFCK_PROVISIONER,TFCK_CONNECTION
`})
	var out, stderr bytes.Buffer
	code := runIn([]string{root, "--format", "json"}, &out, &stderr)
	var r analysis.Report
	if code != 0 || stderr.Len() != 0 || json.Unmarshal(out.Bytes(), &r) != nil || len(r.Suppressed) != 5 || len(r.Diagnostics) != 1 ||
		r.Diagnostics[0].Code != "TFCK_IGNORE" || !strings.Contains(r.Diagnostics[0].Message, "did not suppress") {
		t.Fatal(code, out.String(), stderr.String())
	}
}

func TestInlineSuppressionFixVerification(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{"main.tf": `locals { item = { name = 1 } }
output "hidden" { value = local.item.nmae } # tfck:ignore TFCK_EXPRESSION
output "chain" { value = local.itme.nmae } # tfck:ignore TFCK_EXPRESSION
output "repair" { value = local.itme.name }
`})
	if code, out, stderr := fixOutput(root, "--write", "--format", "json"); code != 0 || strings.Count(out, `"diagnostic_id"`) != 1 || !strings.Contains(stderr, "verification") {
		t.Fatal(code, out, stderr)
	}
	src := fixRead(t, root, "main.tf")
	if !strings.Contains(src, "local.item.nmae } # tfck:ignore") || !strings.Contains(src, "local.itme.nmae } # tfck:ignore") || !strings.Contains(src, `"repair" { value = local.item.name }`) {
		t.Fatal(src)
	}
}

func TestInlineSuppressionAnchorsAndStaleComments(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{
		"main.tf": `# tfck:ignore TFCK-V002,TFCK_REFERENCE
resource "fixture_probe" "here" {
  other = var.not_declared
}
locals {
  quoted = "# tfck:ignore TFCK_REFERENCE"
  text = <<-EOT
    # tfck:ignore TFCK_NONEXISTENT
    EOT
  plain = 1 # tfck:ignore TFCK_CAN
  unknown = try(0) # tfck:ignore TFCK_TRY,TFCK_NONEXISTENT
  missing = 1 # tfck:ignore
  wildcard = 1 # tfck:ignore *
  /* tfck:ignore TFCK_TRY
  */ unrelated = try(0)
  /* tfck:ignore TFCK_TRY */ prefix = try(0)
}
`,
		"other.tf.json": `{"output":{"bad":{"value":"${var.other_missing} # tfck:ignore TFCK_REFERENCE"}}}`,
		"schema.json":   `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/fixture":{"resource_schemas":{"fixture_probe":{"block":{"attributes":{"value":{"type":"bool","required":true}}}}}}}}`,
	})
	// The schema's required argument is named value. Only the header finding
	// is suppressed; the body reference and schema checks keep their anchors.
	var out, stderr bytes.Buffer
	code := runIn([]string{root, "--schema", filepath.Join(root, "schema.json"), "--format", "json"}, &out, &stderr)
	var report analysis.Report
	if code != 1 || stderr.Len() != 0 || json.Unmarshal(out.Bytes(), &report) != nil || len(report.Suppressed) != 2 {
		t.Fatal(code, out.String(), stderr.String())
	}
	seen := map[string][]int{}
	for _, d := range report.Diagnostics {
		seen[d.Code] = append(seen[d.Code], d.Range.Line)
	}
	if len(seen["TFCK_REFERENCE"]) != 2 || len(seen["TFCK_TRY"]) != 2 || len(seen["TFCK_IGNORE"]) != 4 || len(seen["TFCK-V002"]) != 0 {
		t.Fatal(seen, out.String())
	}
}

func TestInlineSuppressionUnavailableChecks(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{"main.tf": `variable "n" { type = number }
# tfck:ignore TFCK-V001
resource "fixture_item" "x" {
  count = var.n # tfck:ignore TFCK_COUNT
}
output "x" { value = var.n } # tfck:ignore TFCK_REQUIRED
locals { plain = 1 } # tfck:ignore TFCK_NULL_USE
locals { also_plain = 1 } # tfck:ignore TFCK_COERCE
locals { unchecked = 1 } # tfck:ignore TFCK-V007
locals { no_rpc = 1 } # tfck:ignore TFCK-V010
`})
	var out, stderr bytes.Buffer
	if code := runIn([]string{root, "--format", "json", "--fail-on", "warn", "--require-complete"}, &out, &stderr); code != 3 || strings.Contains(out.String(), "TFCK_IGNORE") || !strings.Contains(out.String(), "TFCK_COUNT") {
		t.Fatal(code, out.String(), stderr.String())
	}
	fixFixture(t, root, map[string]string{"main.tf": `# tfck:ignore TFCK_RANGE,TFCK_ENUM,TFCK_NULL_USE
locals { x = 1 }
`})
	out.Reset()
	if code := runIn([]string{root, "--mode", "concrete", "--profile", "strict", "--fail-on", "warn"}, &out, &stderr); code != 0 || strings.Contains(out.String(), "TFCK_IGNORE") {
		t.Fatal(code, out.String(), stderr.String())
	}
}

func TestInlineSuppressionPartialAndSkippedExpressions(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{"main.tf": `variable "obj" { type = any }
output "value" { value = var.obj.field } # tfck:ignore TFCK_EXPRESSION
resource "terraform_data" "disabled" {
  count = 0
  input = try(1) # tfck:ignore TFCK_TRY
}
locals { stale = 0 } # tfck:ignore TFCK_TRY
`})
	var out, stderr bytes.Buffer
	if code := runIn([]string{root, "--format", "json", "--fail-on", "warn"}, &out, &stderr); code != 1 || stderr.Len() > 0 {
		t.Fatal(code, out.String(), stderr.String())
	}
	var report analysis.Report
	if json.Unmarshal(out.Bytes(), &report) != nil || len(report.Diagnostics) != 1 || report.Diagnostics[0].Code != "TFCK_IGNORE" || report.Diagnostics[0].Range.Line != 7 {
		t.Fatal(out.String())
	}
}

func TestInlineSuppressionInputAndSyntax(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{
		"main.tf":          `variable "n" { type = number }`,
		"terraform.tfvars": "# tfck:ignore TFCK_TYPE\nn = \"not a number\"\n",
	})
	var out, stderr bytes.Buffer
	args := []string{root, "--mode", "concrete", "--format", "json", "--fail-on", "warn"}
	if code := runIn(args, &out, &stderr); code != 0 || !strings.Contains(out.String(), `"suppressed"`) {
		t.Fatal(code, out.String(), stderr.String())
	}
	fixFixture(t, root, map[string]string{"terraform.tfvars.json": `{"n": "# tfck:ignore TFCK_TYPE"}`})
	out.Reset()
	if code := runIn(args, &out, &stderr); code != 1 || !strings.Contains(out.String(), "TFCK_TYPE") || strings.Contains(out.String(), "TFCK_IGNORE") {
		t.Fatal(code, out.String(), stderr.String())
	}
	files := map[string][]byte{"main.tf": []byte(`output "x" { value = } # tfck:ignore TFCK_EXPRESSION`)}
	ds := editorDiagnostics(t.Context(), analysis.Options{}, root, files)
	if len(ds) != 1 || ds[0].Code != "TFCK_EXPRESSION" || ds[0].Severity != "error" {
		t.Fatal(ds)
	}
	files = map[string][]byte{
		"main.tf":      []byte(`variable "n" { type = number }`),
		"other.tfvars": []byte("n = \"not a number\" // tfck:ignore TFCK_TYPE\n"),
	}
	for _, d := range editorDiagnostics(t.Context(), analysis.Options{}, root, files) {
		if d.File == "other.tfvars" {
			t.Fatal(d)
		}
	}
}

func TestWaivers(t *testing.T) {
	dir := t.TempDir()
	id := strings.Repeat("a", 24)
	for text, ok := range map[string]bool{
		`{}`: true, `{"` + id + `":"reviewed"}`: true,
		`{"` + id + `":" "}`: false, `{"short":"reviewed"}`: false, `[]`: false, `{`: false,
	} {
		path := filepath.Join(dir, "w.json")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readWaivers(path); (err == nil) != ok {
			t.Error(text, err)
		}
	}
	if _, err := readWaivers(filepath.Join(dir, "none")); err == nil {
		t.Error("accepted a missing file")
	}
	where := &area{top: dir}
	if findingID(where, dir, id) != id {
		t.Error("the id of the top changed")
	}
	a, b := findingID(where, filepath.Join(dir, "a"), id), findingID(where, filepath.Join(dir, "b"), id)
	if a == b || a == id || len(a) != 24 {
		t.Error("ids of roots:", a, b)
	}
}

func TestDeferredCannotBeWaived(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{"main.tf": "resource \"sample\" \"x\" {}\n", "w.json": "{}"})
	t.Chdir(root)
	args := "--format json --require-complete --suppress w.json"
	code, out, stderr := runAt(t, args)
	var report analysis.Report
	if err := json.Unmarshal([]byte(out), &report); err != nil || code != 3 || report.Deferred == 0 {
		t.Fatal(code, out, stderr)
	}
	reasons := map[string]string{}
	for _, d := range report.Diagnostics {
		reasons[d.ID] = "reviewed"
	}
	data, err := json.Marshal(reasons)
	if err != nil {
		t.Fatal(err)
	}
	fixFixture(t, root, map[string]string{"w.json": string(data)})
	if code, after, stderr := runAt(t, args); code != 3 || after != out {
		t.Fatal(code, after, stderr)
	}
}
