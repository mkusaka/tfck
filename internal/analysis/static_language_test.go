package analysis

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

func TestStaticLanguageTerraformValidate(t *testing.T) {
	block := func(header, body string) string { return header + " {\n" + body + "\n}\n" }
	const resource = `resource "terraform_data" "example"`
	const data = `data "terraform_remote_state" "example"`
	const output = `output "example"`
	const variable = `variable "value"`
	const moduleCall = `module "example"`
	r := func(body string) string { return block(resource, body) }
	lifecycle := func(body string) string { return r(block("lifecycle", body)) }
	requirements := func(body string) string { return block("terraform", block("required_providers", body)) }
	call := func(body string) string { return block(moduleCall, "source = \"./child\"\n"+body) }
	condition := func(name, expr string) string {
		return block(name, "condition = "+expr+"\nerror_message = \"invalid\"")
	}
	secret := block(variable, "type = string\nephemeral = true")
	choice := block(`variable "choose"`, "type = bool")
	childSecret := block(variable, "ephemeral = true\ndefault = \"fixture_marker\"")
	childOutput := childSecret + block(output, "value = var.value")
	triggers := r("") + "resource \"terraform_data\" \"other\" {\nlifecycle {\nreplace_triggered_by = "
	tests := []struct {
		name, source, child string
		rejects             bool // Terraform validate, not plan
		code, suggestion    string
	}{
		{"sensitive root", block(output, `value = sensitive("fixture_marker")`), "", true, "TFCK_SENSITIVE", ""},
		{"partially sensitive root", block(output, `value = { x = sensitive("fixture_marker"), y = 1 }`), "", true, "TFCK_SENSITIVE", ""},
		{"sensitive root opted in", block(output, `value = sensitive("fixture_marker")`+"\nsensitive = true"), "", false, "", ""},
		{"cleared sensitivity", block(output, `value = nonsensitive(sensitive("fixture_marker"))`), "", false, "", ""},
		{"clearing outer sensitivity keeps marked children", block(output, `value = nonsensitive(sensitive({ x = sensitive("fixture_marker") }))`), "", true, "TFCK_SENSITIVE", ""},
		{"sensitivity only on selected member", block(output, `value = { x = sensitive("fixture_marker"), y = 1 }.y`), "", false, "", ""},
		{"child may return sensitive value", call(""), block(output, `value = sensitive("fixture_marker")`), false, "", ""},
		// Validate treats module call results as unknown here; tfck can follow the output.
		{"caller sees child sensitivity", call("") + block(output, "value = module.example.example"), block(output, `value = sensitive("fixture_marker")`), false, "TFCK_SENSITIVE", ""},
		{"caller sees child sensitive flag", call("") + block(output, "value = module.example.example"), block(output, `value = "fixture_marker"`+"\nsensitive = true"), false, "TFCK_SENSITIVE", ""},
		{"virtual output projection excludes sensitive sibling", choice + call("count = var.choose ? 1 : 0") + block(output, "value = module.example[0].example.public"), block(output, `value = { public = 1, extra = sensitive("fixture_marker") }`), false, "", ""},
		{"ephemeral root value", secret + block(output, "value = { x = var.value }"), "", true, "TFCK_EPHEMERAL", ""},
		{"terraform applying is ephemeral", block(output, "value = terraform.applying"), "", true, "TFCK_EPHEMERAL", ""},
		{"terraform workspace is not ephemeral", block(output, "value = terraform.workspace"), "", false, "", ""},
		{"ephemeral root declaration", block(output, "value = 1\nephemeral = true"), "", true, "TFCK_EPHEMERAL", ""},
		{"non-ephemeral root declaration", block(output, "value = 1\nephemeral = false"), "", false, "", ""},
		{"ephemeral child output needs flag", call(""), childOutput, true, "TFCK_EPHEMERAL", ""},
		{"ephemeral child output allowed", call(""), childSecret + block(output, "value = var.value\nephemeral = true"), false, "", ""},
		// The declared lifetime matters at plan even for a literal child value.
		{"caller sees child ephemeral flag", call("") + block(output, "value = module.example.example"), block(output, `value = "fixture_marker"`+"\nephemeral = true"), false, "TFCK_EPHEMERAL", ""},
		{"explicitly cleared ephemeral value", secret + r("input = ephemeralasnull(var.value)"), "", false, "", ""},
		{"ephemeral module input needs flag", secret + call("value = var.value"), block(variable, ""), true, "TFCK_EPHEMERAL", ""},
		{"ephemeral module input allowed", secret + call("value = { x = var.value }"), block(variable, "ephemeral = true"), false, "", ""},
		{"ephemeral managed argument via local", secret + block("locals", "forwarded = { x = var.value }") + r("input = local.forwarded"), "", true, "TFCK_EPHEMERAL", ""},
		{"ephemeral argument on empty expansion", secret + r("count = 0\ninput = var.value"), "", true, "TFCK_EPHEMERAL", ""},
		{"ephemeral argument on empty for_each expansion", secret + r("for_each = {}\ninput = { key = each.key, secret = var.value }"), "", true, "TFCK_EPHEMERAL", ""},
		{"ephemeral data argument", secret + block(data, "backend = \"local\"\nconfig = { path = var.value }"), "", true, "TFCK_EPHEMERAL", ""},
		{"ephemeral count", secret + r("count = var.value == null ? 0 : 1"), "", true, "TFCK_EPHEMERAL", ""},
		{"sensitive count allowed", block(variable, "type = number\nsensitive = true") + r("count = var.value"), "", false, "", ""},
		{"ephemeral for_each", secret + r("for_each = toset([var.value])"), "", true, "TFCK_EPHEMERAL", ""},
		{"ephemeral map value not a key", secret + r("for_each = { key = var.value }"), "", false, "", ""},
		{"ephemeral precondition allowed", secret + lifecycle(condition("precondition", "var.value != null")), "", false, "", ""},
		{"ephemeral postcondition allowed", secret + lifecycle(condition("postcondition", "var.value != null")), "", false, "", ""},
		{"ephemeral validation allowed", block(variable, "ephemeral = true\n"+condition("validation", "var.value != null")), "", false, "", ""},
		{"ephemeral assert allowed", secret + block(`check "example"`, condition("assert", "var.value != null")), "", false, "", ""},
		{"ephemeral provisioner and connection allowed", secret + r(block(`provisioner "local-exec"`, "command = var.value")+block("connection", "host = var.value")), "", false, "", ""},
		{"variable argument typo", block(variable, "sensitiv = true"), "", true, "TFCK_ARGUMENT", "sensitive"},
		{"variable block typo", block(variable, block("validaton", "")), "", true, "TFCK_BLOCK", "validation"},
		{"output value typo", block(output, "valu = 1"), "", true, "TFCK_ARGUMENT", "value"},
		{"module source typo", block(moduleCall, `sorce = "./child"`), "", true, "TFCK_ARGUMENT", "source"},
		{"module input still allowed", call("enable = true"), `variable "enable" {}`, false, "", ""},
		{"module meta typo", call("for_ech = {}"), `variable "enable" { default = false }`, true, "TFCK_ARGUMENT", "for_each"},
		{"module unexpected block", call(block("work", "")), `variable "enable" { default = false }`, true, "TFCK_BLOCK", ""},
		{"module escaping valid", call(block("_", "enable = true")), `variable "enable" {}`, false, "", ""},
		{"duplicate module escape block", call(block("_", "empty = true") + block("_", "")), `variable "empty" {}`, true, "TFCK_DUPLICATE", ""},
		{"module source can use const inputs", block(variable, "const = true\ndefault = \"./child\"") + block(moduleCall, "source = var.value"), block(output, "value = 1"), false, "", ""},
		{"empty module source", block(moduleCall, `source = ""`), "", true, "TFCK_META", ""},
		{"lifecycle argument typo on empty resource", r("count = 0\n" + block("lifecycle", "prevent_destoy = true")), "", true, "TFCK_ARGUMENT", "prevent_destroy"},
		{"lifecycle block typo", lifecycle(block("preconditon", "")), "", true, "TFCK_BLOCK", "precondition"},
		{"terraform typo", block("terraform", `required_versio = ">= 1"`), "", true, "TFCK_ARGUMENT", "required_version"},
		{"required_providers entry typo", requirements(`terraform = { sorce = "terraform.io/builtin/terraform" }`), "", true, "TFCK_ARGUMENT", "source"},
		{"required_providers valid entry", requirements(`terraform = { source = "terraform.io/builtin/terraform", configuration_aliases = [terraform.other] }`), "", false, "", ""},
		{"required_providers bad entry type", requirements(`terraform = []`), "", true, "TFCK_META", ""},
		{"required_providers source is constant", requirements(`terraform = { source = local.source }`), "", true, "TFCK_META", ""},
		{"required_providers legacy version syntax", requirements(`terraform = "invalid"`), "", true, "TFCK_META", ""},
		{"required_providers non-normalized local name", requirements(`Terraform = {}`), "", true, "TFCK_META", ""},
		{"required_providers alias must use local name", requirements(`terraform = { configuration_aliases = [wrong.other] }`), "", true, "TFCK_META", ""},
		{"required_providers duplicate", requirements("") + requirements(""), "", true, "TFCK_DUPLICATE", ""},
		{"backend may use backend arguments", block("terraform", block(`backend "local"`, `path = "fixture.tfstate"`)), "", false, "", ""},
		{"cloud is free-form", block("terraform", block("cloud", `organization = "fixture"`)), "", false, "", ""},
		{"duplicate backend", block("terraform", block(`backend "local"`, "")) + block("terraform", block(`backend "local"`, "")), "", true, "TFCK_DUPLICATE", ""},
		{"cloud conflicts with backend", block("terraform", block(`backend "local"`, "")+block("cloud", "")), "", true, "TFCK_META", ""},
		{"locals cannot contain blocks", block("locals", block("nested", "")), "", true, "TFCK_BLOCK", ""},
		{"moved typo", block("moved", "form = terraform_data.old\nto = terraform_data.example") + r(""), "", true, "TFCK_ARGUMENT", "from"},
		{"removed lifecycle typo", block("removed", "from = terraform_data.old\n"+block("lifecycle", "destory = false")), "", true, "TFCK_ARGUMENT", "destroy"},
		{"removed missing from", block("removed", ""), "", true, "TFCK_REQUIRED", ""},
		{"import typo", r("") + block("import", `id = "fixture"`+"\ntoo = terraform_data.example"), "", true, "TFCK_ARGUMENT", "to"},
		{"import missing id and identity", r("") + block("import", "to = terraform_data.example"), "", true, "TFCK_REQUIRED", ""},
		{"import identity allowed", r("") + block("import", "to = terraform_data.example\nidentity = { id = \"fixture\" }"), "", false, "", ""},
		{"import cannot use id and identity", r("") + block("import", "to = terraform_data.example\nid = \"fixture\"\nidentity = {}"), "", true, "TFCK_META", ""},
		{"check typo", choice + block(`check "example"`, condition("assrt", "var.choose")), "", true, "TFCK_BLOCK", "assert"},
		{"check needs an assertion", block(`check "example"`, ""), "", true, "TFCK_REQUIRED", ""},
		{"validation missing error message", block(variable, block("validation", "condition = var.value != null")), "", true, "TFCK_REQUIRED", ""},
		{"validation needs its own variable", choice + block(variable, condition("validation", "var.choose")), "", true, "TFCK_META", ""},
		{"precondition cannot be constant", lifecycle(condition("precondition", "true")), "", true, "TFCK_META", ""},
		{"postcondition typo", choice + lifecycle(block("postcondition", "condition = var.choose\nerror_mesage = \"invalid\"")), "", true, "TFCK_ARGUMENT", "error_message"},
		{"assert missing condition", block(`check "example"`, block("assert", `error_message = "invalid"`)), "", true, "TFCK_REQUIRED", ""},
		{"error_message references checked", choice + lifecycle(block("precondition", "condition = var.choose\nerror_message = local.missing")), "", true, "TFCK_REFERENCE", ""},
		{"provider alias constant", choice + block(`provider "terraform"`, "alias = var.choose"), "", true, "TFCK_META", ""},
		{"provider version constant", choice + block(`provider "terraform"`, "version = var.choose"), "", true, "TFCK_META", ""},
		{"provider reserved argument", block(`provider "terraform"`, "count = 1"), "", true, "TFCK_ARGUMENT", ""},
		{"provider reserved lifecycle block", block(`provider "terraform"`, block("lifecycle", "")), "", true, "TFCK_BLOCK", ""},
		{"provider argument free-form", secret + block(`provider "terraform"`, "setting = var.value"), "", false, "", ""},
		{"ignore_changes unknown attribute", lifecycle("ignore_changes = [missing]"), "", true, "TFCK_LIFECYCLE_PATH", ""},
		{"ignore_changes all", lifecycle("ignore_changes = all"), "", false, "", ""},
		{"ignore_changes dynamic attribute path", lifecycle(`ignore_changes = [input.deep["key"], input[0], "input"]`), "", false, "", ""},
		{"ignore_changes invalid static reference", lifecycle(`ignore_changes = [input[var.value]]`), "", true, "TFCK_LIFECYCLE_PATH", ""},
		{"ignore_changes invalid index", lifecycle(`ignore_changes = [id[0]]`), "", true, "TFCK_LIFECYCLE_PATH", ""},
		{"replace_triggered_by unknown attribute", triggers + "[terraform_data.example.missing]\n}\n}", "", false, "TFCK_LIFECYCLE_PATH", ""},
		{"replace_triggered_by dynamic attribute path", triggers + "[terraform_data.example.input[\"key\"]]\n}\n}", "", false, "", ""},
		{"replace_triggered_by instance key", r("count = 1") + "resource \"terraform_data\" \"other\" {\ncount = 1\nlifecycle {\nreplace_triggered_by = [terraform_data.example[count.index].id]\n}\n}", "", false, "", ""},
		{"replace_triggered_by requires resource reference", choice + lifecycle("replace_triggered_by = [var.choose]"), "", true, "TFCK_LIFECYCLE_PATH", ""},
		{"prevent_destroy constant", choice + lifecycle("prevent_destroy = var.choose"), "", true, "TFCK_META", ""},
		{"create_before_destroy constant", choice + lifecycle("create_before_destroy = var.choose"), "", true, "TFCK_META", ""},
		{"destroy accepts convertible string", lifecycle(`prevent_destroy = "false"`), "", false, "", ""},
		{"duplicate lifecycle", r(block("lifecycle", "") + block("lifecycle", "")), "", true, "TFCK_DUPLICATE", ""},
		{"action trigger requires actions and events", lifecycle(block("action_trigger", "")), "", true, "TFCK_REQUIRED", ""},
		{"unsupported dynamic block with empty collection", r(block(`dynamic "fixture_missing"`, "for_each = []\n"+block("content", ""))), "", true, "TFCK_BLOCK", ""},
		{"data lifecycle disallows managed argument", block(data, "backend = \"local\"\n"+block("lifecycle", "prevent_destroy = true")), "", true, "TFCK_ARGUMENT", ""},
		{"data lifecycle precondition allowed", choice + block(data, "backend = \"local\"\n"+block("lifecycle", condition("precondition", "var.choose"))), "", false, "", ""},
		{"description constant", choice + block(output, "value = 1\ndescription = var.choose"), "", true, "TFCK_META", ""},
		{"output sensitivity flag constant", choice + block(output, "value = 1\nsensitive = var.choose"), "", true, "TFCK_META", ""},
		{"root output cannot be deprecated", block(output, `value = 1`+"\ndeprecated = \"use another output\""), "", true, "TFCK_META", ""},
		{"child output can be deprecated", call(""), block(output, `value = 1`+"\ndeprecated = \"use another output\""), false, "", ""},
		{"variable can be deprecated", block(variable, `deprecated = "use another variable"`), "", false, "", ""},
		{"const flag requires constant", choice + block(variable, "const = var.choose\ndefault = 1"), "", true, "TFCK_META", ""},
		{"const variable cannot be ephemeral", block(variable, "const = true\nephemeral = true\ndefault = 1"), "", true, "TFCK_META", ""},
		{"typed output converts value", block(output, "value = 1\ntype = string"), "", false, "", ""},
		{"typed output rejects wrong type", block(output, "value = 1\ntype = bool"), "", true, "TFCK_TYPE", ""},
		{"typed output discards extra sensitive field", block(output, "value = { public = 1, extra = sensitive(2) }\ntype = object({ public = number })"), "", false, "", ""},
		{"provisioner when is a keyword", choice + r(block(`provisioner "local-exec"`, "command = \"fixture\"\nwhen = var.choose")), "", true, "TFCK_META", ""},
		{"provisioner accepts legacy quoted keywords", r(block(`provisioner "local-exec"`, `command = "fixture"`+"\nwhen = \"create\"\non_failure = \"continue\"")), "", false, "", ""},
		{"resource cannot have two connection blocks", r(block("connection", "") + block("connection", "")), "", true, "TFCK_DUPLICATE", ""},
		{"reserved variable name", block(`variable "count"`, ""), "", true, "TFCK_NAME", ""},
		{"depends_on static list", r("depends_on = local.items") + block("locals", "items = []"), "", true, "TFCK_META", ""},
		{"depends_on rejects resource attribute", r("") + block(`resource "terraform_data" "other"`, "depends_on = [terraform_data.example.id]"), "", true, "TFCK_META", ""},
		{"depends_on accepts resource instance", r("count = 1") + block(`resource "terraform_data" "other"`, "depends_on = [terraform_data.example[0]]"), "", false, "", ""},
		{"depends_on accepts module output", call("") + r("depends_on = [module.example.example]"), block(output, "value = 1"), false, "", ""},
		{"depends_on rejects bare namespace", r("depends_on = [local]"), "", true, "TFCK_META", ""},
		{"depends_on accepts quoted reference", r("") + block(`resource "terraform_data" "other"`, `depends_on = ["terraform_data.example"]`), "", false, "", ""},
		{"module providers static map", call("providers = true"), block(output, "value = 1"), true, "TFCK_META", ""},
		{"missing module source", block(moduleCall, ""), "", true, "TFCK_REQUIRED", ""},
		{"local module cannot specify version", call(`version = "1.0"`), block(output, "value = 1"), true, "TFCK_META", ""},
		{"language edition", block("terraform", "language = TF2021"), "", false, "", ""},
		{"language edition must be a keyword", block("terraform", `language = "TF2021"`), "", true, "TFCK_META", ""},
		{"JSON lifecycle paths", `{"resource":{"terraform_data":{"example":{},"other":{"lifecycle":{"ignore_changes":["input.deep"],"replace_triggered_by":["terraform_data.example.input"]}}}}}`, "", false, "", ""},
		{"JSON output name typo", `{"output":{"example":{"valu":1}}}`, "", true, "TFCK_ARGUMENT", "value"},
		{"action trigger refers to undeclared action", lifecycle(block("action_trigger", "events = [before_create]\nactions = [action.fixture_missing.example]")), "", true, "TFCK_REFERENCE", ""},
		// Explicit compatibility gaps outside these static checks.
		{"duplicate provider configs", block(`provider "terraform"`, "") + block(`provider "terraform"`, ""), "", true, "TFCK_DUPLICATE", ""},
		{"unknown provisioner plugin", r(block(`provisioner "fixture_missing"`, "")), "", true, "", ""},
		{"invalid built-in traversal under try", block(output, "value = try(path.absent, null)"), "", true, "TFCK_REFERENCE", ""},
		{"invalid built-in depends_on attribute", r("depends_on = [path.absent]"), "", true, "TFCK_REFERENCE", ""},
		{"invalid module source address", block(moduleCall, `source = "???"`), "", true, "TFCK_META", ""},
		{"unavailable count binding under try", block(output, "value = try(count.index, 0)"), "", true, "TFCK_REFERENCE", ""},
		{"module source referencing a non-const input", block(variable, `default = "./child"`) + block(moduleCall, "source = var.value"), block(output, "value = 1"), true, "TFCK_META", ""},
		{"unknown language edition", block("terraform", "language = FUTURE"), "", true, "TFCK_META", ""},
		{"release build does not accept experiments", block("terraform", "experiments = []"), "", true, "TFCK_META", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opt := snapshot(t, tt.source)
			if strings.HasPrefix(tt.source, "{") {
				opt.Files["main.tf.json"] = opt.Files["main.tf"]
				delete(opt.Files, "main.tf")
			}
			if tt.child != "" {
				opt.Files["child/main.tf"] = []byte(tt.child)
			}
			t.Run("tfck", func(t *testing.T) {
				opt.Trace = true
				report := check(t, opt)
				raw, err := json.Marshal([]any{report, report.Nodes})
				if err != nil || strings.Contains(string(raw), "fixture_marker") {
					t.Fatal("report failed to serialize or exposed a marked value")
				}
				if tt.code == "" {
					if report.Errors != 0 {
						t.Fatal(report.Diagnostics)
					}
					return
				}
				for _, d := range report.Diagnostics {
					if d.Severity == "error" && d.Code == tt.code && d.Suggestion == tt.suggestion {
						return
					}
				}
				t.Fatalf("want %s with suggestion %q: %+v", tt.code, tt.suggestion, report.Diagnostics)
			})
			t.Run("terraform", func(t *testing.T) {
				bin := os.Getenv("TFCK_TERRAFORM")
				if bin == "" {
					t.Skip("TFCK_TERRAFORM is not set")
				}
				for name, bytes := range opt.Files {
					path := filepath.Join(opt.Root, name)
					if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, bytes, 0600); err != nil {
						t.Fatal(err)
					}
				}
				run := func(args ...string) ([]byte, error) {
					cmd := exec.CommandContext(t.Context(), bin, args...)
					cmd.Dir = opt.Root
					cmd.Env = append(cmd.Environ(), "TF_IN_AUTOMATION=1", "TF_CLI_ARGS=", "TF_CLI_ARGS_init=", "TF_CLI_ARGS_validate=")
					return cmd.Output()
				}
				initOut, initErr := run("init", "-backend=false", "-input=false", "-no-color")
				out, err := run("validate", "-json", "-no-color")
				var result struct {
					Valid *bool `json:"valid"`
				}
				if json.Unmarshal(out, &result) != nil || result.Valid == nil || *result.Valid != (err == nil) || *result.Valid == tt.rejects || !tt.rejects && initErr != nil {
					t.Fatalf("want Terraform rejects=%t (init %v: %s, validate %v): %s", tt.rejects, initErr, initOut, err, out)
				}
			})
		})
	}
}

func TestEphemeralSchemaBoundaries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schema.json")
	if err := os.WriteFile(path, []byte(`{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/sample":{
  "resource_schemas":{"sample_example":{"block":{
    "attributes":{"plain":{"type":"string","optional":true},"secret":{"type":"string","optional":true,"write_only":true},
      "object":{"optional":true,"nested_type":{"nesting_mode":"single","attributes":{"plain":{"type":"string","optional":true,"sensitive":true},"secret":{"type":"string","optional":true,"write_only":true}}}},
      "labels":{"type":["map","string"],"optional":true}},
    "block_types":{"nested":{"nesting_mode":"list","block":{"attributes":{"plain":{"type":"string","optional":true},"secret":{"type":"string","optional":true,"write_only":true}}}}}}}},
  "ephemeral_resource_schemas":{"sample_example":{"block":{"attributes":{"plain":{"type":"string","optional":true}}}}}
}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	registry, err := provider.Load(path, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ name, block, code, certainty string }{
		{"unknown schema", `resource "unavailable_example" "r" { plain = var.secret }`, "", ""},
		{"ephemeral block", `ephemeral "sample_example" "r" { plain = var.secret }`, "", ""},
		{"plain", `resource "sample_example" "r" { plain = var.secret }`, "TFCK_EPHEMERAL", "definite"},
		{"write only", `resource "sample_example" "r" { secret = var.secret }`, "", ""},
		{"sensitive is not write only", `resource "sample_example" "r" { object = { plain = var.secret } }`, "TFCK_EPHEMERAL", "definite"},
		{"write only object member", `resource "sample_example" "r" { object = { secret = var.secret } }`, "", ""},
		{"nested write only", "resource \"sample_example\" \"r\" {\nnested { secret = var.secret }\n}", "", ""},
		{"nested plain", "resource \"sample_example\" \"r\" {\nnested { plain = var.secret }\n}", "TFCK_EPHEMERAL", "definite"},
		{"dynamic nested plain", "resource \"sample_example\" \"r\" {\ndynamic \"nested\" {\nfor_each = var.items\ncontent { plain = var.secret }\n}\n}", "TFCK_EPHEMERAL", "possible"},
		{"unknown count", "resource \"sample_example\" \"r\" {\ncount = var.size\nplain = var.secret\n}", "TFCK_EPHEMERAL", "possible"},
		{"nested lifecycle paths", "resource \"sample_example\" \"r\" {\nlifecycle { ignore_changes = [nested[0].plain, labels[\"some_key\"], object.secret] }\n}", "", ""},
		{"unknown nested lifecycle field", "resource \"sample_example\" \"r\" {\nlifecycle { ignore_changes = [nested[0].absent] }\n}", "TFCK_LIFECYCLE_PATH", "definite"},
		{"unknown lifecycle schema", "resource \"unavailable_example\" \"r\" {\nlifecycle { ignore_changes = [absent] }\n}", "", ""},
		{"unknown trigger schema", "resource \"unavailable_example\" \"r\" {}\nresource \"sample_example\" \"s\" {\nlifecycle { replace_triggered_by = [unavailable_example.r.absent] }\n}", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			opt := snapshot(t, `variable "secret" {
  type = string
  ephemeral = true
}
variable "size" { type = number }
variable "items" { type = list(string) }
`+tt.block)
			opt.Provider = registry
			report := check(t, opt)
			if tt.code == "" && report.Errors == 0 {
				return
			}
			for _, d := range report.Diagnostics {
				if d.Severity == "error" && d.Code == tt.code && d.Certainty == tt.certainty && d.Actual == "" && d.ProviderMessage == "" {
					return
				}
			}
			t.Fatal(report.Diagnostics)
		})
	}
}
