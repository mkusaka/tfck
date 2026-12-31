package analysis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

func TestReplacements(t *testing.T) {
	schema := filepath.Join(t.TempDir(), "schema.json")
	if err := os.WriteFile(schema, []byte(`{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/example":{"provider":{"block":{}},"resource_schemas":{"example_db":{"block":{"attributes":{
		"name":{"type":"string","optional":true},"port":{"type":"number","optional":true},"size":{"type":"number","optional":true}}}}}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	db := func(body string) string { return "resource \"example_db\" \"a\" {\n" + body + "\n}\n" }
	const env = "variable \"env\" { type = string }\n"
	child := func(name string) string {
		return "module \"m\" {\n  source = \"./c\"\n  name = " + name + "\n}\n"
	}
	const module = "variable \"name\" { type = string }\n"
	for _, tc := range []struct{ name, before, after, childBefore, childAfter, want string }{
		{"literal", db(`name = "a"`), db(`name = "b"`), "", "", "example_db.a"},
		{"local", "locals { n = \"a\" }\n" + db("name = local.n"), "locals { n = \"b\" }\n" + db("name = local.n"), "", "", "example_db.a"},
		{"template", env + db(`name = "${var.env}-db"`), env + db(`name = "${var.env}-database"`), "", "", "example_db.a"},
		{"module argument", child(`"a"`), child(`"b"`), module + db("name = var.name"), module + db("name = var.name"), "module.m.example_db.a"},

		{"same value", db(`name = "a"`), "locals { n = \"a\" }\n" + db("name = local.n"), "", "", ""},
		{"same number", db("port = 1"), db(`port = "1"`), "", "", ""},
		{"updated in place", db("size = 1"), db("size = 2"), "", "", ""},
		{"unknown", env + db("name = var.env"), env + db("name = lower(var.env)"), "", "", ""},
		{"new argument", db(""), db(`name = "a"`), "", "", ""},
		{"ignored", db(`name = "a"`), db("name = \"b\"\nlifecycle { ignore_changes = [name] }"), "", "", ""},
		{"ignores all", db(`name = "a"`), db("name = \"b\"\nlifecycle { ignore_changes = all }"), "", "", ""},
		{"sensitive", "variable \"n\" {\n  type = string\n  sensitive = true\n}\n" + db("name = var.n"), "variable \"n\" {\n  type = string\n  sensitive = true\n}\n" + db(`name = "x${var.n}"`), "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg, err := provider.Load(schema, "")
			if err != nil {
				t.Fatal(err)
			}
			write := func(root, main, c string) {
				if err := os.MkdirAll(filepath.Join(root, "c"), 0700); err != nil {
					t.Fatal(err)
				}
				if os.WriteFile(filepath.Join(root, "main.tf"), []byte(main), 0600) != nil || os.WriteFile(filepath.Join(root, "c", "main.tf"), []byte(c), 0600) != nil {
					t.Fatal("cannot write the module")
				}
			}
			base, root := t.TempDir(), t.TempDir()
			write(base, tc.before, tc.childBefore)
			write(root, tc.after, tc.childAfter)
			got := ""
			for _, d := range check(t, Options{Root: root, Base: base, Provider: reg, Replacing: map[string][]string{"registry.terraform.io/hashicorp/example/example_db": {"name", "port"}}}).Diagnostics {
				if d.Code == "TFCK_REPLACE" {
					_, rest, _ := strings.Cut(d.Message, "replaces ")
					got, _, _ = strings.Cut(rest, ":")
				}
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
