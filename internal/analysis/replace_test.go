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
		{"protected", db(`name = "a"`), db("name = \"b\"\nlifecycle { prevent_destroy = true }"), "", "", "example_db.a, but prevent_destroy makes such a plan fail"},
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

func TestReplacementsByEnvironment(t *testing.T) {
	schema := filepath.Join(t.TempDir(), "schema.json")
	if err := os.WriteFile(schema, []byte(`{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/example":{"provider":{"block":{}},"resource_schemas":{"example_db":{"block":{"attributes":{"name":{"type":"string","optional":true}}}}}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	const main = "variable \"name\" {\n  type = string\n  default = \"x\"\n}\nresource \"example_db\" \"a\" { name = var.name }\n"
	run := func(before, after map[string]string) (out []string) {
		reg, err := provider.Load(schema, "")
		if err != nil {
			t.Fatal(err)
		}
		dirs := []string{t.TempDir(), t.TempDir()}
		for i, files := range []map[string]string{before, after} {
			for name, text := range files {
				path := filepath.Join(dirs[i], name)
				if os.MkdirAll(filepath.Dir(path), 0700) != nil || os.WriteFile(path, []byte(text), 0600) != nil {
					t.Fatal("cannot write", name)
				}
			}
		}
		for _, d := range check(t, Options{Root: dirs[1], Base: dirs[0], Provider: reg, Replacing: map[string][]string{"registry.terraform.io/hashicorp/example/example_db": {"name"}}}).Diagnostics {
			if d.Code == "TFCK_REPLACE" {
				_, when, _ := strings.Cut(d.Message, "another")
				out = append(out, strings.TrimPrefix(when, ", ")+" "+d.Actual)
			}
		}
		return out
	}
	for _, tc := range []struct {
		name          string
		before, after map[string]string
		want          string
	}{
		{"one environment", map[string]string{"main.tf": main, "dev.tfvars": `name = "a"`, "envs/prod.tfvars": `name = "b"`}, map[string]string{"main.tf": main, "dev.tfvars": `name = "a"`, "envs/prod.tfvars": `name = "c"`}, `when using envs/prod.tfvars "c", was "b"`},
		{"automatic file", map[string]string{"main.tf": main, "terraform.tfvars": `name = "a"`}, map[string]string{"main.tf": main, "terraform.tfvars": `name = "b"`}, `when Terraform loads its automatic variable files "b", was "a"`},
		{"default", map[string]string{"main.tf": main}, map[string]string{"main.tf": strings.Replace(main, `"x"`, `"y"`, 1)}, `when every input with a default is omitted "y", was "x"`},
		{"overridden default", map[string]string{"main.tf": main, "dev.tfvars": `name = "a"`}, map[string]string{"main.tf": strings.Replace(main, `"x"`, `"y"`, 1), "dev.tfvars": `name = "a"`}, ""},
		{"new environment", map[string]string{"main.tf": main, "dev.tfvars": `name = "a"`}, map[string]string{"main.tf": main, "dev.tfvars": `name = "a"`, "new.tfvars": `name = "b"`}, ""},
		{"every input", map[string]string{"main.tf": strings.Replace(main, "var.name", `"a"`, 1), "dev.tfvars": `name = "a"`}, map[string]string{"main.tf": strings.Replace(main, "var.name", `"b"`, 1), "dev.tfvars": `name = "b"`}, ` "b", was "a"`},
	} {
		if got := strings.Join(run(tc.before, tc.after), ";"); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
