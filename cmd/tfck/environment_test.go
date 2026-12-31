package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/lsp"
	"github.com/mkusaka/tfck/internal/provider"
)

func TestEnvironmentInputPrecedence(t *testing.T) {
	root := t.TempDir()
	t.Setenv("TF_VAR_item", "environment")
	t.Setenv("TF_VAR_undeclared", "not valid HCL!?")
	t.Setenv("TF_VAR_CASE_ONLY", "not the declared spelling")
	t.Setenv("TF_VAR_child_input", "not a root input")
	fixFixture(t, root, map[string]string{"terraform.tfvars": `item = "native"`, "terraform.tfvars.json": `{"item":"json"}`,
		"a.auto.tfvars": `item = "early"`, "z.auto.tfvars.json": `{"item":"late"}`, "first.tfvars": `item = "explicit"`, "second.tfvars": `item = "explicit two"`,
		"child/main.tf": `variable "child_input" { default = "child default" }
output "result" { value = var.child_input }
`})
	for _, tc := range []struct{ file, want string }{
		{"second.tfvars", "explicit two"}, {"first.tfvars", "explicit"}, {"z.auto.tfvars.json", "late"}, {"a.auto.tfvars", "early"},
		{"terraform.tfvars.json", "json"}, {"terraform.tfvars", "native"}, {"", "environment"},
	} {
		fixFixture(t, root, map[string]string{"main.tf": `variable "item" {
  type    = string
  default = "default"
}
variable "case_only" {
  type    = string
  default = "case default"
}
module "child" { source = "./child" }
check "inputs" {
  assert {
    condition = var.item == "` + tc.want + `" && var.case_only == "case default" && module.child.result == "child default"
    error_message = "Unexpected precedence."
  }
}`})
		args := []string{root, "--fail-on", "warn"}
		if tc.file == "second.tfvars" {
			args = append(args, "--var-file", "first.tfvars", "--var-file", tc.file)
		} else if tc.file == "first.tfvars" {
			args = append(args, "--var-file", tc.file)
		} else {
			args = append(args, "--mode", "concrete")
		}
		var out, stderr bytes.Buffer
		if code := runIn(args, &out, &stderr); code != 0 || !strings.Contains(out.String(), "0 errors, 0 deferred") || strings.Contains(out.String(), "TFCK_") {
			t.Fatal(tc, code, out.String(), stderr.String())
		}
		if tc.file != "" {
			if err := os.Remove(filepath.Join(root, tc.file)); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// Terraform 1.15 console uses literal input for primitive types, but explicit
// any uses HCL. These cases also distinguish empty from absent environment keys.
func TestEnvironmentInputParsing(t *testing.T) {
	for _, tc := range []struct{ typ, raw, condition string }{
		{"string", `"quoted"`, `var.input == "\"quoted\""`}, {"string", "", `var.input == ""`},
		{"", "{ key = 1 }", `var.input == "{ key = 1 }"`}, {"", "", `var.input == ""`},
		{"any", "{ key = 1 }", `var.input.key == 1`}, {"any", `"quoted"`, `var.input == "quoted"`},
		{"any", "null", `var.input == null`}, {"any", "1+2", `var.input == 3`}, {"any", "", ""},
		{"number", "3", `var.input == 3`}, {"number", "1+2", ""}, {"number", `"3"`, ""}, {"number", "null", ""}, {"number", "", ""},
		{"bool", "1", `var.input == true`}, {"bool", `"true"`, ""}, {"bool", "true && true", ""},
		{"list(number)", "[1, 2+3]", `var.input[1] == 5`}, {"object({ name = string })", `{ wrong = "private_value" }`, ""},
		{"string", "null", `var.input == "null"`}, {"any", "var.other", ""},
	} {
		t.Run(tc.typ+"/"+tc.raw, func(t *testing.T) {
			t.Setenv("TF_VAR_input", tc.raw)
			root := t.TempDir()
			src := `variable "input" {}`
			if tc.typ != "" {
				src = `variable "input" { type = ` + tc.typ + ` }`
			}
			if tc.condition != "" {
				src += `
check "result" {
  assert {
    condition = ` + tc.condition + `
    error_message = "Unexpected environment input."
  }
}`
			}
			fixFixture(t, root, map[string]string{"main.tf": src, ".tfck.hcl": "rules {\n  TFCK_UNTYPED = \"off\"\n}\n"})
			var out, stderr bytes.Buffer
			exit := runIn([]string{root, "--mode", "concrete", "--fail-on", "warn", "--format", "json"}, &out, &stderr)
			var r analysis.Report
			if stderr.Len() > 0 || json.Unmarshal(out.Bytes(), &r) != nil || strings.Contains(out.String(), "private_value") {
				t.Fatal(exit, out.String(), stderr.String())
			}
			if tc.condition == "" {
				if exit != 1 || r.Errors != 1 || len(r.Diagnostics) != 1 || r.Diagnostics[0].Range != (analysis.Location{File: "main.tf", Line: 1, Column: 1, EndLine: 1, EndColumn: 17}) ||
					r.Diagnostics[0].Code != "TFCK_TYPE" || !strings.Contains(r.Diagnostics[0].Message, "TF_VAR_input") || r.Diagnostics[0].Actual != "" {
					t.Fatal(exit, out.String())
				}
			} else if exit != 0 || len(r.Diagnostics) != 0 {
				t.Fatal(exit, out.String())
			}
		})
	}
}

func TestEnvironmentInputPrivacyAndExpansion(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{
		"main.tf": `variable "labels" { type = set(string) }
variable "config" { type = any }
locals { copy = var.config }
resource "fixture_item" "example" {
  for_each = var.labels
  label = each.key
  settings = local.copy
}
output "result" { value = fixture_item.example }
output "missing" { value = local.copy.absent }
`,
		"schema.json":  `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/fixture":{"resource_schemas":{"fixture_item":{"block":{"attributes":{"label":{"type":"string","optional":true},"settings":{"nested_type":{"nesting_mode":"single","attributes":{"name":{"type":"string","optional":true}}},"optional":true}}}}}}}}`,
		"catalog.json": `{"version":1,"resources":{"fixture_item":{"label":[{"kind":"enum","values":["allowed"]}]}}}`,
	})
	flags := []string{"--schema", filepath.Join(root, "schema.json"), "--catalog", filepath.Join(root, "catalog.json")}
	var out, stderr bytes.Buffer
	args := append([]string{root, "--format", "json"}, flags...)
	symbolic := runIn(args, &out, &stderr)
	baseline := out.String()
	t.Setenv("TF_VAR_labels", `["private_input_key"]`)
	t.Setenv("TF_VAR_config", `{ private_input_field = "private_input_value" }`)
	out.Reset()
	if code := runIn(args, &out, &stderr); code != symbolic || out.String() != baseline {
		t.Fatal("symbolic output depended on environment")
	}
	for _, command := range []string{"--format text", "--format json", "--format sarif", "debug", "explain local.copy", "type local.copy"} {
		out.Reset()
		args := append(strings.Fields(command), append(flags, "--mode", "concrete")...)
		if strings.HasPrefix(command, "-") {
			args = append([]string{root}, args...)
		} else {
			args = append(args, "--root", root)
		}
		exit := runIn(args, &out, &stderr)
		raw := out.String()
		if exit != 1 || stderr.Len() != 0 || strings.Contains(raw, "private_input_") || strings.Contains(raw, "TFCK_KEY") {
			t.Fatal(command, exit, raw, stderr.String())
		}
		if !strings.HasPrefix(command, "type") && (!strings.Contains(raw, "TFCK-V007") || !strings.Contains(raw, "TFCK-V001")) {
			t.Fatal("environment instances were not checked", raw)
		}
		if command == "type local.copy" && (!strings.Contains(raw, `"known":true`) || !strings.Contains(raw, `"sensitive":false`)) {
			t.Fatal(raw)
		}
	}
}

func TestProviderConfigEnvironmentPrivacyAndSuppressionCoverage(t *testing.T) {
	root := t.TempDir()
	t.Setenv("TF_VAR_config", `{ private_input_field = "private_input_value" }`)
	fixFixture(t, root, map[string]string{
		"main.tf": `variable "config" { type = any }
provider "fixture" {
  settings = var.config
}
locals { stale = 1 } # tfck:ignore TFCK-V006
`,
		"schema.json": `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/fixture":{"provider":{"block":{"attributes":{"settings":{"nested_type":{"nesting_mode":"single","attributes":{"name":{"type":"string","optional":true}}},"optional":true}}}}}}}`,
	})
	var out, stderr bytes.Buffer
	args := []string{root, "--mode", "concrete", "--format", "json", "--schema", filepath.Join(root, "schema.json")}
	code := runIn(args, &out, &stderr)
	var r analysis.Report
	if code != 1 || stderr.Len() != 0 || strings.Contains(out.String(), "private_input_") || json.Unmarshal(out.Bytes(), &r) != nil ||
		len(r.Diagnostics) != 2 || r.Diagnostics[0].Code != "TFCK-V001" || r.Diagnostics[0].Address != "provider.fixture" || r.Diagnostics[1].Code != "TFCK_IGNORE" {
		t.Fatal(code, out.String(), stderr.String())
	}
}

func TestEditorEnvironmentInputPreviews(t *testing.T) {
	root := t.TempDir()
	t.Setenv("TF_VAR_enable", "1")
	fixFixture(t, root, map[string]string{"terraform.tfvars": `label = "allowed"`,
		"catalog.json": `{"version":1,"resources":{"fixture_item":{"label":[{"kind":"enum","values":["allowed"]}]}}}`})
	files := map[string][]byte{
		"main.tf": []byte(`variable "enable" { default = 0 }
variable "label" { type = string }
resource "fixture_item" "example" {
  count = var.enable
  label = var.label
}`),
		"test.tfvars": []byte(`label = "not permitted"`),
	}
	reg, err := provider.Load("", filepath.Join(root, "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, concrete := range []bool{false, true} {
		found := false
		for _, d := range editorDiagnostics(t.Context(), analysis.Options{Concrete: concrete, Provider: reg}, root, files) {
			found = found || d.File == "test.tfvars" && d.Code == "TFCK-V007"
		}
		if found != concrete {
			t.Fatal(concrete, found)
		}
	}
}

func TestEditorEnvironmentHoverPrivacy(t *testing.T) {
	t.Setenv("TF_VAR_label", "private_hover_value")
	uri := (&url.URL{Scheme: "file", Path: filepath.Join(t.TempDir(), "main.tf")}).String()
	const text = "variable \"label\" { type = string }\nlocals { result = tonumber(var.label) }\n"
	var in, out bytes.Buffer
	for _, msg := range []obj{
		{"method": "initialize", "id": 1, "params": obj{}},
		{"method": "textDocument/didOpen", "params": obj{"textDocument": obj{"uri": uri, "version": 1, "text": text}}},
		{"method": "textDocument/hover", "id": 2, "params": obj{"textDocument": obj{"uri": uri}, "position": obj{"line": 1, "character": 32}}},
	} {
		b, _ := json.Marshal(msg)
		fmt.Fprintf(&in, "Content-Length: %d\r\n\r\n%s", len(b), b)
	}
	err := lsp.Serve(&in, &out, func(root string, files map[string][]byte) []lsp.Diagnostic {
		return editorDiagnostics(t.Context(), analysis.Options{Concrete: true}, root, files)
	})
	raw := out.String()
	if err != nil || !strings.Contains(raw, "var.label : string") || !strings.Contains(raw, "TFCK_EXPRESSION") || strings.Contains(raw, "private_hover_value") {
		t.Fatal(err, raw)
	}
}

func TestEnvironmentInputLiveProviderPrivacy(t *testing.T) {
	bin := os.Getenv("TFCK_AWS_PROVIDER")
	if bin == "" {
		t.Skip("TFCK_AWS_PROVIDER is not set")
	}
	root := t.TempDir()
	const source = `variable "label" { type = string }
resource "aws_iam_policy" "example" { policy = var.label }
`
	fixFixture(t, root, map[string]string{"main.tf": source})
	t.Setenv("TF_VAR_label", "not_json_private_value")
	var out, stderr bytes.Buffer
	args := []string{root, "--mode", "concrete", "--format", "json", "--provider-validation", "rpc", "--provider-bin", bin}
	if code := runIn(args, &out, &stderr); code != 1 || stderr.Len() != 0 || !strings.Contains(out.String(), "TFCK-V010") ||
		strings.Contains(out.String(), "private_value") || strings.Contains(out.String(), "provider_message") {
		t.Fatal(code, out.String(), stderr.String())
	}
	fixFixture(t, root, map[string]string{"main.tf": "# tfck:ignore TFCK-V010\n" + source})
	out.Reset()
	if code := runIn(args, &out, &stderr); code != 0 || !strings.Contains(out.String(), `"suppressed"`) || strings.Contains(out.String(), "private_value") {
		t.Fatal(code, out.String(), stderr.String())
	}
	t.Setenv("TF_VAR_label", `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:ListAllMyBuckets","Resource":"*"}]}`)
	out.Reset()
	if code := runIn(append(args, "--fail-on", "warn"), &out, &stderr); code != 1 || !strings.Contains(out.String(), "TFCK_IGNORE") || strings.Contains(out.String(), `"suppressed"`) {
		t.Fatal(code, out.String(), stderr.String())
	}
}
