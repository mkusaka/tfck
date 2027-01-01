package analysis

import (
	"slices"
	"strings"
	"testing"
)

// A configuration with override files means the same as the merged
// configuration, so both give the same findings apart from their positions.
func TestLanguageOverridesMerge(t *testing.T) {
	messages := func(files map[string]string) []string {
		var out []string
		for _, d := range check(t, Options{Root: languageTree(t, files)}).Diagnostics {
			out = append(out, d.Code+" "+d.Severity+" "+d.Address+" "+d.Message)
		}
		slices.Sort(out)
		return out
	}
	for _, tc := range []struct {
		name          string
		split, merged map[string]string
		finds         string // part of a finding that both must have
	}{
		{"argument replaced", map[string]string{"main.tf": "resource \"terraform_data\" \"r\" {\n  input = 1\n  triggers_replace = var.nope\n}\n", "x_override.tf": "resource \"terraform_data\" \"r\" {\n  input = var.bad\n}\n"}, map[string]string{"main.tf": "resource \"terraform_data\" \"r\" {\n  input = var.bad\n  triggers_replace = var.nope\n}\n"}, "var.bad"},
		{"lifecycle arguments merge", map[string]string{"main.tf": "resource \"terraform_data\" \"r\" {\n  lifecycle {\n    prevent_destroy = \"p\"\n    create_before_destroy = \"c\"\n  }\n}\n", "x_override.tf": "resource \"terraform_data\" \"r\" {\n  lifecycle {\n    prevent_destroy = true\n  }\n}\n"}, map[string]string{"main.tf": "resource \"terraform_data\" \"r\" {\n  lifecycle {\n    prevent_destroy = true\n    create_before_destroy = \"c\"\n  }\n}\n"}, "create_before_destroy"},
		{"nested blocks replaced by type", map[string]string{"main.tf": "resource \"terraform_data\" \"r\" {\n  provisioner \"local-exec\" {}\n  connection {}\n}\n", "x_override.tf": "resource \"terraform_data\" \"r\" {\n  provisioner \"local-exec\" {\n    command = \"x\"\n  }\n}\n"}, map[string]string{"main.tf": "resource \"terraform_data\" \"r\" {\n  provisioner \"local-exec\" {\n    command = \"x\"\n  }\n  connection {}\n}\n"}, "host"},
		{"dynamic replaces static blocks", map[string]string{"main.tf": "resource \"terraform_data\" \"r\" {\n  provisioner \"local-exec\" {}\n}\n", "x_override.tf": "resource \"terraform_data\" \"r\" {\n  dynamic \"provisioner\" {\n    for_each = []\n    content {}\n  }\n}\n"}, map[string]string{"main.tf": "resource \"terraform_data\" \"r\" {\n  dynamic \"provisioner\" {\n    for_each = []\n    content {}\n  }\n}\n"}, ""},
		{"locals", map[string]string{"main.tf": "locals {\n  a = 1\n  b = var.nope\n}\noutput \"o\" { value = local.a + local.b }\n", "x_override.tf": "locals { a = \"x\" }\n"}, map[string]string{"main.tf": "locals {\n  a = \"x\"\n  b = var.nope\n}\noutput \"o\" { value = local.a + local.b }\n"}, "var.nope"},
		{"required providers merge by name", map[string]string{"main.tf": "terraform {\n  required_providers {\n    a = { source = \"bad address here\" }\n    b = { source = \"x/b/c/d\" }\n  }\n}\n", "x_override.tf": "terraform {\n  required_providers {\n    a = { source = \"hashicorp/a\" }\n  }\n}\n"}, map[string]string{"main.tf": "terraform {\n  required_providers {\n    a = { source = \"hashicorp/a\" }\n    b = { source = \"x/b/c/d\" }\n  }\n}\n"}, "Invalid provider source address"},
		{"backend replaced by cloud", map[string]string{"main.tf": "terraform {\n  backend \"s9\" {}\n  language = TF1\n}\n", "x_override.tf": "terraform {\n  cloud {\n    organization = \"o\"\n    workspaces { name = \"n\" }\n  }\n}\n"}, map[string]string{"main.tf": "terraform {\n  cloud {\n    organization = \"o\"\n    workspaces { name = \"n\" }\n  }\n  language = TF1\n}\n"}, "language edition"},
		{"setting replaced", map[string]string{"main.tf": "terraform {\n  required_version = \"nope\"\n}\n", "x_override.tf": "terraform {\n  required_version = \">= 1.0\"\n}\n"}, map[string]string{"main.tf": "terraform {\n  required_version = \">= 1.0\"\n}\n"}, ""},
		{"settings only in the override", map[string]string{"main.tf": "locals { a = 1 }\n", "x_override.tf": "terraform {\n  required_version = \"nope\"\n}\n"}, map[string]string{"main.tf": "locals { a = 1 }\nterraform {\n  required_version = \"nope\"\n}\n"}, "Invalid version constraint"},
		{"module argument", map[string]string{"main.tf": "module \"m\" {\n  source = \"./c\"\n  n = 1\n}\n", "x_override.tf": "module \"m\" {\n  n = \"x\"\n}\n"}, map[string]string{"main.tf": "module \"m\" {\n  source = \"./c\"\n  n = \"x\"\n}\n"}, ""},
		{"aliased provider", map[string]string{"main.tf": "provider \"a\" {\n  alias = \"x\"\n  region = var.no1\n}\nprovider \"a\" {\n  region = var.no2\n}\n", "x_override.tf": "provider \"a\" {\n  alias = \"x\"\n  region = \"r\"\n}\n"}, map[string]string{"main.tf": "provider \"a\" {\n  alias = \"x\"\n  region = \"r\"\n}\nprovider \"a\" {\n  region = var.no2\n}\n"}, "var.no2"},
		{"default configuration declared by override", map[string]string{"main.tf": "locals { a = 1 }\n", "x_override.tf": "provider \"a\" {\n  version = \"nope\"\n}\n"}, map[string]string{"main.tf": "locals { a = 1 }\nprovider \"a\" {\n  version = \"nope\"\n}\n"}, "version"},
		{"variable and output", map[string]string{"main.tf": "variable \"v\" {\n  type = number\n  default = \"x\"\n}\noutput \"o\" {\n  value = var.v\n  sensitive = \"s\"\n}\n", "x_override.tf": "variable \"v\" { default = 1 }\noutput \"o\" { sensitive = false }\n"}, map[string]string{"main.tf": "variable \"v\" {\n  type = number\n  default = 1\n}\noutput \"o\" {\n  value = var.v\n  sensitive = false\n}\n"}, ""},
		{"JSON module", map[string]string{"main.tf.json": "{\"module\":{\"m\":{\"source\":\"./c\",\"n\":1}}}", "override.tf.json": "{\"module\":{\"m\":{\"n\":\"x\"}}}"}, map[string]string{"main.tf.json": "{\"module\":{\"m\":{\"source\":\"./c\",\"n\":\"x\"}}}"}, ""},
		{"JSON variable", map[string]string{"main.tf.json": "{\"variable\":{\"v\":{\"type\":\"number\",\"default\":\"x\"}},\"output\":{\"o\":{\"value\":\"${var.v + var.nope}\"}}}", "override.tf.json": "{\"variable\":{\"v\":{\"default\":1}}}"}, map[string]string{"main.tf.json": "{\"variable\":{\"v\":{\"type\":\"number\",\"default\":1}},\"output\":{\"o\":{\"value\":\"${var.v + var.nope}\"}}}"}, "var.nope"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, files := range []map[string]string{tc.split, tc.merged} {
				files["c/main.tf"] = "variable \"n\" { type = number }\n"
			}
			got, want := messages(tc.split), messages(tc.merged)
			if !slices.Equal(got, want) || tc.finds != "" && !strings.Contains(strings.Join(want, "\n"), tc.finds) {
				t.Errorf("got:\n%s\nmerged:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}
