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

const scopeResource = `resource "terraform_data" "a" {}` + "\n"
const scopeEach = `resource "terraform_data" "a" { for_each = { k = 1 } }` + "\n"
const scopeModule = `module "child" { source = "./child" }` + "\n"

func move(from, to string) string      { return "moved {\n from = " + from + "\n to = " + to + "\n}\n" }
func importing(to, body string) string { return "import {\n to = " + to + "\n " + body + "\n}\n" }
func provision(kind, body string) string {
	return "resource \"terraform_data\" \"a\" {\n provisioner \"" + kind + "\" {\n " + body + "\n }\n}\n"
}
func checkData(body string) string {
	return `check "probe" {
 data "terraform_remote_state" "example" {
 ` + body + `
 }
 assert {
  condition = data.terraform_remote_state.example.outputs != null
  error_message = "Invalid output."
 }
}`
}

var scopeCases = []struct{ name, source, child, tfError, code string }{
	{"moved declared", scopeResource + move("terraform_data.a", "terraform_data.b"), "", "Moved object still exists", "TFCK_MOVED"},
	{"moved missing destination", move("terraform_data.a", "terraform_data.b"), "", "", ""},
	{"moved different resource types", move("terraform_data.a", "example_item.b"), "", "", ""},
	{"moved same", move("terraform_data.a", "terraform_data.a"), "", "Redundant move statement", "TFCK_MOVED"},
	{"moved duplicate from", move("terraform_data.a", "terraform_data.b") + move("terraform_data.a", "terraform_data.c"), "", "Ambiguous move statements", "TFCK_MOVED"},
	{"moved identical statements", move("terraform_data.a", "terraform_data.b") + move("terraform_data.a", "terraform_data.b"), "", "", ""},
	{"moved conflicting to", move("terraform_data.a", "terraform_data.c") + move("terraform_data.b", "terraform_data.c"), "", "Ambiguous move statements", "TFCK_MOVED"},
	{"moved cycle", move("terraform_data.a", "terraform_data.b") + move("terraform_data.b", "terraform_data.a"), "", "Cyclic dependency", "TFCK_MOVED"},
	{"moved chain", move("terraform_data.a", "terraform_data.b") + move("terraform_data.b", "terraform_data.c"), "", "", ""},
	{"moved nested cycle", move("module.a", "module.b") + move("module.b.terraform_data.a", "module.a.terraform_data.a"), "", "Cyclic dependency", "TFCK_MOVED"},
	{"moved mixed endpoint cycle", move("terraform_data.a", "terraform_data.b") + move("terraform_data.b[0]", "terraform_data.a[0]"), "", "Cyclic dependency", "TFCK_MOVED"},
	{"moved nesting without cycle", move("module.a", "module.b") + move("module.a.terraform_data.a", "terraform_data.a"), "", "", ""},
	{"moved indexed chain", move(`terraform_data.a[0]`, `terraform_data.b[0]`) + move(`terraform_data.b[0]`, `terraform_data.c[0]`), "", "", ""},
	{"moved reindex", scopeEach + move("terraform_data.a", `terraform_data.a["k"]`), "", "", ""},
	{"moved reindex backwards", scopeResource + move(`terraform_data.a[0]`, "terraform_data.a"), "", "", ""},
	{"moved known key", scopeEach + move(`terraform_data.a["k"]`, "terraform_data.b"), "", "Moved object still exists", "TFCK_MOVED"},
	{"moved independent rekeys", scopeEach + move(`terraform_data.a["old-k"]`, `terraform_data.a["k"]`) + move(`terraform_data.a["old-j"]`, `terraform_data.a["j"]`), "", "", ""},
	{"moved indexed cycle", move(`terraform_data.a["j"]`, `terraform_data.a["k"]`) + move(`terraform_data.a["k"]`, `terraform_data.a["j"]`), "", "Cyclic dependency", "TFCK_MOVED"},
	{"moved absent key", scopeEach + move(`terraform_data.a["j"]`, "terraform_data.b"), "", "", ""},
	{"moved module", scopeModule + move("module.child", "module.old"), scopeResource, "Moved object still exists", "TFCK_MOVED"},
	{"moved child resource", scopeModule + move("module.child.terraform_data.a", "terraform_data.b"), scopeResource, "Moved object still exists", "TFCK_MOVED"},
	{"removed resource", scopeResource + `removed { from = terraform_data.a }`, "", "Removed resource still exists", "TFCK_REMOVED"},
	{"removed module", scopeModule + `removed { from = module.child }`, scopeResource, "Removed module still exists", "TFCK_REMOVED"},
	{"removed absent", `removed { from = terraform_data.old }`, "", "", ""},
	{"removed zero instances", `resource "terraform_data" "a" { count = 0 }
removed { from = terraform_data.a }`, "", "Removed resource still exists", "TFCK_REMOVED"},
	{"removed instance", scopeEach + `removed { from = terraform_data.a["k"] }`, "", "Resource instance keys not allowed", "TFCK_REMOVED"},
	{"import absent", importing("terraform_data.a", `id = "example"`), "", "Configuration for import target does not exist", "TFCK_IMPORT"},
	{"import missing id", scopeResource + importing("terraform_data.a", ""), "", "At least one of 'id' or 'identity'", "TFCK_IMPORT"},
	{"import both", scopeResource + importing("terraform_data.a", "id = \"example\"\n identity = { id = \"example\" }"), "", "Only one of 'id' or 'identity'", "TFCK_IMPORT"},
	{"import null id", scopeResource + importing("terraform_data.a", "id = null"), "", "Invalid import id argument", "TFCK_IMPORT"},
	{"import empty id", scopeResource + importing("terraform_data.a", `id = ""`), "", "Invalid import id argument", "TFCK_IMPORT"},
	{"import wrong id type", scopeResource + importing("terraform_data.a", "id = []"), "", "Incorrect value type", "TFCK_IMPORT"},
	{"import numeric id", scopeResource + importing("terraform_data.a", "id = 123"), "", "", ""},
	{"import wrong identity type", scopeResource + importing("terraform_data.a", "identity = []"), "", "Incorrect value type", "TFCK_IMPORT"},
	{"import missing identity field", scopeResource + importing("terraform_data.a", "identity = {}"), "", "attribute \"id\" is required", "TFCK_IMPORT"},
	{"import null identity", scopeResource + importing("terraform_data.a", "identity = null"), "", "Invalid import identity argument", "TFCK_IMPORT"},
	{"import bad key", scopeEach + importing("terraform_data.a[each.value]", "id = \"example\"\n for_each = {k = true}"), "", "Invalid resource instance key", "TFCK_IMPORT"},
	{"import absent key", scopeEach + importing("terraform_data.a[each.key]", "id = each.value\n for_each = {j = \"example\"}"), "", "Configuration for import target does not exist", "TFCK_IMPORT"},
	{"import missing key", scopeEach + importing("terraform_data.a", `id = "example"`), "", "The target resource is using for_each", "TFCK_IMPORT"},
	{"import scalar collection", scopeResource + importing("terraform_data.a", "id = \"example\"\n for_each = \"example\""), "", "Invalid for_each argument", "TFCK_IMPORT"},
	{"import ephemeral collection", `variable "imports" {
 type = map(string)
 default = {k = "example"}
 ephemeral = true
}
` + scopeEach + importing("terraform_data.a[each.key]", "id = each.value\n for_each = var.imports"), "", "Invalid for_each argument", "TFCK_IMPORT"},
	{"import null collection", scopeResource + importing("terraform_data.a", "id = \"example\"\n for_each = null"), "", "", ""},
	{"import tuple keys", scopeEach + importing("terraform_data.a[each.value]", "id = \"example\"\n for_each = [\"k\"]"), "", "", ""},
	{"import sensitive key", scopeEach + importing("terraform_data.a[each.value]", "id = each.value\n for_each = sensitive({k = \"example\"})"), "", "Import address index expression cannot be sensitive", "TFCK_IMPORT"},
	{"import key function", scopeEach + importing("terraform_data.a[tostring(each.key)]", "id = each.value\n for_each = {k = \"example\"}"), "", "Function calls not allowed", "TFCK_IMPORT"},
	{"import sensitive values", scopeEach + importing("terraform_data.a[each.key]", "id = each.value\n for_each = sensitive({k = \"example\"})"), "", "", ""},
	{"import child target", scopeModule + importing("module.child.terraform_data.a", `id = "example"`), scopeResource, "", ""},
	{"import missing child target", scopeModule + importing("module.child.terraform_data.old", `id = "example"`), scopeResource, "Configuration for import target does not exist", "TFCK_IMPORT"},
	{"import declared in child", scopeModule, scopeResource + importing("terraform_data.old", `id = "example"`), "", ""},
	{"check typo", checkData("backend = \"local\"\n workspce = \"example\""), "", "Unsupported argument", "TFCK-V001"},
	{"check forbids count", checkData("backend = \"local\"\n count = 1"), "", `Invalid "count" attribute`, "TFCK_CHECK_DATA"},
	{"check missing argument", checkData(`workspace = "example"`), "", "Missing required argument", "TFCK-V002"},
	{"check valid", checkData(`backend = "local"`), "", "", ""},
	{"provisioner zero count", strings.Replace(provision("local-exec", "command = []"), "{\n", "{\n count = 0\n", 1), "", "Incorrect attribute value type", "TFCK_PROVISIONER"},
	{"provisioner reads another empty resource", `resource "terraform_data" "a" { count = 0 }
resource "terraform_data" "b" {
 count = 0
 provisioner "local-exec" { command = terraform_data.a[0].output }
}`, "", "", ""},
	{"provisioner missing", provision("local-exec", ""), "", "Missing required argument", "TFCK_PROVISIONER"},
	{"provisioner typo", provision("local-exec", "command = \"true\"\n quiett = true"), "", "Unsupported argument", "TFCK_PROVISIONER"},
	{"provisioner type", provision("local-exec", "command = []"), "", "Incorrect attribute value type", "TFCK_PROVISIONER"},
	{"provisioner converts", provision("local-exec", "command = \"true\"\n quiet = \"true\""), "", "", ""},
	{"remote exec alternatives", provision("remote-exec", "inline = [\"true\"]\n script = \"example\""), "", "Invalid remote-exec", "TFCK_PROVISIONER"},
	{"file alternatives", provision("file", "destination = \"example\"\n source = \"example\"\n content = \"example\""), "", "Cannot set both", "TFCK_PROVISIONER"},
	{"connection name", provision("remote-exec", "inline = [\"true\"]\n connection {\n host = \"example\"\n passwrd = \"example\"\n }"), "", "Unsupported argument", "TFCK_CONNECTION"},
	{"connection type", provision("remote-exec", "inline = [\"true\"]\n connection {\n host = \"example\"\n port = []\n }"), "", "Incorrect attribute value type", "TFCK_CONNECTION"},
	{"connection unused", `resource "terraform_data" "a" {
 connection { unrecognized = true }
}`, "", "", ""},
	{"connection requires base host", `resource "terraform_data" "a" {
 connection { user = "example" }
 provisioner "remote-exec" {
  inline = ["true"]
  connection { host = "example" }
 }
}`, "", "Missing required argument", "TFCK_CONNECTION"},
	{"connection valid", provision("remote-exec", "inline = [\"true\"]\n connection { host = self.output }"), "", "", ""},
}

func TestScopeBlocks(t *testing.T) {
	for _, c := range scopeCases {
		t.Run(c.name, func(t *testing.T) {
			opt := snapshot(t, c.source)
			if c.child != "" {
				opt.Files["child/main.tf"] = []byte(c.child)
			}
			r := check(t, opt)
			if c.code == "" {
				for _, d := range r.Diagnostics {
					if d.Severity == "error" || d.Severity == "deferred" && d.Code != "TFCK_CONDITION" {
						t.Fatal(r.Diagnostics)
					}
				}
				return
			}
			for _, d := range r.Diagnostics {
				if d.Code == c.code && d.Severity == "error" && d.Range.File == "main.tf" && d.Expected != "" {
					if c.name == "import absent" && !strings.Contains(d.Message, "-generate-config-out") {
						t.Fatal(d)
					}
					return
				}
			}
			t.Fatal(r.Diagnostics)
		})
	}
}

func TestScopeUnknownInstancesAndMarkedValues(t *testing.T) {
	opt := snapshot(t, `variable "instances" { type = number }
resource "terraform_data" "a" {
 count = var.instances
 provisioner "local-exec" { command = [] }
}
`+move("terraform_data.a[0]", "terraform_data.old"))
	r := check(t, opt)
	var possible, deferred bool
	for _, d := range r.Diagnostics {
		possible = possible || d.Code == "TFCK_PROVISIONER" && d.Severity == "error" && d.Certainty == "possible"
		deferred = deferred || d.Code == "TFCK_SCOPE" && strings.Contains(d.Message, "Moved source")
	}
	if !possible || !deferred || r.Errors != 1 {
		t.Fatal(r.Diagnostics)
	}
	opt.Files["main.tf"] = []byte(scopeEach + importing(`terraform_data.a[each.value]`, "id = sensitive(\"private-id\")\n for_each = sensitive({k = \"private-key\"})"))
	r = check(t, opt)
	data, err := json.Marshal(r)
	if err != nil || r.Errors != 1 || strings.Contains(string(data), "private-") {
		t.Fatal("marked import diagnostics were not safely reported")
	}
}

func TestScopeJSON(t *testing.T) {
	opt := snapshot(t, "")
	opt.Files["main.tf.json"] = []byte(`{
  "resource": {"terraform_data": {"a": {"for_each": {"k": 1}, "provisioner": {"local-exec": {"command": "true"}}}}},
  "import": {"for_each": {"k": "example"}, "id": "${each.value}", "to": "terraform_data.a[each.key]"},
  "moved": {"from": "terraform_data.old", "to": "terraform_data.a[\"k\"]"}
}`)
	if r := check(t, opt); r.Errors != 0 || r.Deferred != 0 {
		t.Fatal(r.Diagnostics)
	}
}

func TestScopeTerraform(t *testing.T) {
	bin := os.Getenv("TFCK_TERRAFORM")
	if bin == "" {
		t.Skip("TFCK_TERRAFORM is not set")
	}
	for _, c := range scopeCases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			writeScopeFile(t, root, "main.tf", c.source)
			if c.child != "" {
				writeScopeFile(t, root, "child/main.tf", c.child)
			}
			init, err := scopeTerraform(t, bin, root, "init", "-backend=false", "-input=false", "-no-color")
			if err != nil && c.tfError != "" && strings.Contains(string(init), c.tfError) {
				return
			}
			if err != nil {
				t.Fatalf("init: %v\n%s", err, init)
			}
			validation, err := scopeTerraform(t, bin, root, "validate", "-json")
			var v struct{ Valid *bool }
			if json.Unmarshal(validation, &v) != nil || v.Valid == nil || (*v.Valid != (err == nil)) {
				t.Fatalf("validate: %v\n%s", err, validation)
			}
			if (strings.HasPrefix(c.name, "moved ") || c.name == "removed resource" || c.name == "import absent") && !*v.Valid {
				t.Fatalf("expected plan-only validation: %s", validation)
			}
			plan, err := scopeTerraform(t, bin, root, "plan", "-refresh=false", "-input=false", "-no-color")
			if (err != nil) != (c.tfError != "") || !strings.Contains(string(plan), c.tfError) {
				t.Fatalf("plan: %v\n%s", err, plan)
			}
		})
	}
}

func scopeTerraform(t *testing.T, bin, root string, args ...string) ([]byte, error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), bin, args...)
	cmd.Dir = root
	cmd.Env = append(cmd.Environ(), "TF_IN_AUTOMATION=1", "CHECKPOINT_DISABLE=1", "TF_CLI_ARGS=", "TF_CLI_ARGS_"+args[0]+"=")
	return cmd.CombinedOutput()
}

func writeScopeFile(t *testing.T, root, name, source string) string {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

const scopeProvider = `terraform {
 required_providers {
  demo = { source = "example/demo" }
 }
}
`

func TestScopeProviderSchema(t *testing.T) {
	opt := snapshot(t, scopeProvider)
	path := writeScopeFile(t, opt.Root, "schema.json", `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/example/demo":{
"provider":{"block":{"attributes":{"region":{"type":"string","optional":true},"enabled":{"type":"bool","required":true}}}},
"functions":{"parse":{"parameters":[{"name":"text","type":"string"}],"return_type":["object",{"name":"string"}]}}}}}`)
	var err error
	opt.Provider, err = provider.Load(path, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, body, query, code, expected string }{
		{"config typo", `provider "demo" { regio = "example" }`, "", "TFCK-V001", "region"},
		{"config type", `provider "demo" { region = [] }`, "", "TFCK-V006", "string"},
		{"config missing", `provider "demo" { region = "example" }`, "", "TFCK-V002", "bool"},
		{"config empty defaults", `provider "demo" { alias = "alternate" }`, "", "", ""},
		{"config alias", `provider "demo" {
 alias = "test"
 enabled = true
 region = "example"
}`, "", "", ""},
		{"function type", `locals { value = provider::demo::parse([]) }`, "", "TFCK_EXPRESSION", "string"},
		{"function too few", `locals { value = provider::demo::parse() }`, "", "TFCK_FUNCTION", "1"},
		{"function too many", `locals { value = provider::demo::parse("x", "y") }`, "", "TFCK_FUNCTION", "1"},
		{"function missing", `locals { value = provider::demo::other("x") }`, "", "TFCK_FUNCTION", "parse"},
		{"function catches missing", `locals { value = try(provider::demo::other("x"), null) }`, "", "", ""},
		{"function catches arity", `locals { value = can(provider::demo::parse()) }`, "", "", ""},
		{"function expanded arity", `locals { value = provider::demo::parse(["x", "y"]...) }`, "", "TFCK_FUNCTION", "1"},
		{"function unknown expansion", `variable "args" { type = list(string) }
locals { value = provider::demo::parse(var.args...) }`, "", "", ""},
		{"function return", `locals { value = provider::demo::parse("x").name }`, "local.value", "", ""},
		{"function JSON return", `{"locals":{"value":"${provider::demo::parse(\"x\").name}"}}`, "local.value", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.name == "function JSON return" {
				opt.Files["main.tf"] = []byte(scopeProvider)
				opt.Files["functions.tf.json"] = []byte(c.body)
			} else {
				opt.Files["main.tf"] = []byte(scopeProvider + c.body)
			}
			opt.Query = c.query
			r := check(t, opt)
			if c.code == "" {
				deferred := 0
				if c.name == "config alias" || c.name == "function unknown expansion" {
					deferred = 1
				}
				if r.Errors != 0 || r.Deferred != deferred || c.query != "" && (r.Answer == nil || r.Answer.Type != "string" || r.Answer.Known) {
					t.Fatal(r.Diagnostics, r.Answer)
				}
				return
			}
			for _, d := range r.Diagnostics {
				if d.Severity == "error" && d.Code == c.code && strings.Contains(d.Expected, c.expected) {
					return
				}
			}
			t.Fatal(r.Diagnostics)
		})
	}
}
