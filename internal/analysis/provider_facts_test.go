package analysis

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

const factsSchema = `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/example":{
	"provider":{"block":{}},
	"data_source_schemas":{"example_item":{"block":{}}},
	"resource_schemas":{
		"example_old":{"block":{"deprecated":true}},
		"example_item":{"block":{
			"attributes":{
				"mode":{"type":"string","optional":true,"description":"The mode. Possible values: [\"FAST\", \"SLOW\"]"},
				"port":{"type":"number","optional":true,"description":"Value must be between 1 and 65535, inclusive."}},
			"block_types":{"legacy":{"nesting_mode":"list","block":{"deprecated":true,"attributes":{"port":{"type":"number","optional":true,"description":"Between 1 and 9."}}}}}}}}}}}`

// findings lists "severity code line" for every diagnostic that is not deferred.
func findings(t *testing.T, opt Options) (out []string) {
	t.Helper()
	for _, d := range check(t, opt).Diagnostics {
		if d.Severity != "deferred" {
			out = append(out, d.Severity+" "+d.Code+" "+string(rune('0'+d.Range.Line)))
		}
	}
	return out
}

func TestSchemaFacts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schema.json")
	if err := os.WriteFile(path, []byte(factsSchema), 0600); err != nil {
		t.Fatal(err)
	}
	item := func(body string) string { return "resource \"example_item\" \"a\" {\n" + body + "\n}\n" }
	for _, tc := range []struct{ name, source, want string }{
		{"listed value", item(`mode = "FAST"`), ""},
		{"other case", item(`mode = "fast"`), ""},
		{"unlisted value", item(`mode = "QUICK"`), "warning TFCK-V012 2"},
		{"port", item("port = 70000"), "warning TFCK-V012 2"},
		{"last port", item("port = 65535"), ""},
		{"unknown port", item("port = var.port") + "variable \"port\" { type = number }", ""},
		{"nested deprecated block", item("legacy {\nport = 12\n}"), "warning TFCK-V012 3,warning TFCK-V004 2"},
		{"validation permits an invalid port", item("port = var.port") + "variable \"port\" {\n  type = number\n  validation {\n    condition = var.port >= 1 && var.port <= 70000\n    error_message = \"m\"\n  }\n}", "warning TFCK_RANGE 7"},
		{"deprecated type", `resource "example_old" "a" {}`, "warning TFCK-V004 1"},
		{"misspelled type", `resource "example_itme" "a" {}`, "error TFCK-V013 1"},
		{"missing data source", `data "example_old" "a" {}`, "error TFCK-V013 1"},
		{"other provider", `resource "other_item" "a" {}`, ""},
		{"misspelled removed type", "removed {\nfrom = example_itme.a\n}", "warning TFCK_REMOVED 2"},
		{"removed type of an older version", "removed {\nfrom = example_something_else.a\n}", ""},
		{"misspelled moved type", item("") + "moved {\nfrom = example_itme.b\nto = example_item.a\n}", "warning TFCK_MOVED 5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg, err := provider.Load(path, "")
			if err != nil {
				t.Fatal(err)
			}
			opt := snapshot(t, tc.source)
			opt.Provider = reg
			got := findings(t, opt)
			want := strings.Split(tc.want, ",")
			slices.Sort(got)
			slices.Sort(want)
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Fatalf("got %v, want %v", got, want)
			}
		})
	}
}

func TestDuplicateImports(t *testing.T) {
	block := func(to, id string) string { return "import {\nto = " + to + "\nid = \"" + id + "\"\n}\n" }
	source := "resource \"terraform_data\" \"a\" { for_each = toset([\"x\", \"y\"]) }\nresource \"terraform_data\" \"b\" {}\n"
	for _, tc := range []struct{ name, imports, want string }{
		{"two instances", block(`terraform_data.a["x"]`, "1") + block(`terraform_data.a["y"]`, "2"), ""},
		{"same resource", block("terraform_data.b", "1") + block("terraform_data.b", "2"), "error TFCK_IMPORT 8"},
		{"same object", block("terraform_data.b", "1") + block(`terraform_data.a["y"]`, "1"), "warning TFCK_IMPORT 9"},
	} {
		if got := strings.Join(findings(t, snapshot(t, source+tc.imports)), ","); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestImportIDs(t *testing.T) {
	bin := os.Getenv("TFCK_TEST_FIXTURE")
	if bin == "" {
		t.Skip("TFCK_TEST_FIXTURE is not set")
	}
	reg, err := provider.Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if err := reg.Attach(t.Context(), bin); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ id, severity string }{
		{"group/name", ""}, {"crash", "deferred"}, {"name", "error"}, {"unconfigured", "deferred"}, {"group/other", ""},
	} {
		opt := snapshot(t, "resource \"fixture_item\" \"a\" { label = \"ok\" }\nimport {\nto = fixture_item.a\nid = \""+tc.id+"\"\n}\n")
		opt.Provider = reg
		got, message := "", ""
		for _, d := range check(t, opt).Diagnostics {
			got, message = d.Severity, d.ProviderMessage
		}
		if got != tc.severity || tc.severity == "error" && message != "Unexpected import ID expected GROUP/NAME, got name" {
			t.Errorf("%s: got %q %q, want %q", tc.id, got, message, tc.severity)
		}
	}
}

func TestConventions(t *testing.T) {
	const source = `variable "a" {}
module "git" { source = "git::https://example.com/x.git" }
module "pinned" { source = "git::https://example.com/x.git?ref=v1" }
module "registry" { source = "hashicorp/consul/aws" }
resource "example_item" "a" { count = 1 }
locals {
  index = example_item.a.0.id
  wrap  = "${var.a}"
  map   = lookup({ x = 1 }, "x")
}
`
	run := func(level string) string {
		opt := snapshot(t, source)
		opt.Rules = map[string]string{}
		for _, code := range []string{"TFCK_UNTYPED", "TFCK_UNPINNED", "TFCK_LEGACY"} {
			if level != "" {
				opt.Rules[code] = level
			}
		}
		var got []string
		for _, f := range findings(t, opt) {
			if strings.Contains(f, "UNTYPED") || strings.Contains(f, "UNPINNED") || strings.Contains(f, "LEGACY") {
				got = append(got, strings.TrimPrefix(f, "warning TFCK_"))
			}
		}
		slices.Sort(got)
		return strings.Join(got, ",")
	}
	if got := run(""); got != "" {
		t.Error("enabled by default:", got)
	}
	if got, want := run("warning"), "LEGACY 7,LEGACY 8,LEGACY 9,UNPINNED 2,UNPINNED 4,UNPINNED 5,UNTYPED 1"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
