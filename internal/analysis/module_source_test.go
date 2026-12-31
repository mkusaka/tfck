package analysis

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInstalledModule(t *testing.T) {
	const git = "git::https://github.com/example/label.git"
	for _, test := range []struct {
		name, call, source, version string
		found                       bool
	}{
		{"registry", `source = "example/label/null"`, "registry.terraform.io/example/label/null", "1.2.0", true},
		{"registry submodule", `source = "example/label/null//sub"`, "registry.terraform.io/example/label/null//sub", "1.2.0", true},
		{"other submodule", `source = "example/label/null//sub"`, "registry.terraform.io/example/label/null", "1.2.0", false},
		{"private registry", `source = "registry.example.com/example/label/null"`, "registry.example.com/example/label/null", "1.2.0", true},
		{"other registry", `source = "example/label/null"`, "registry.example.com/example/label/null", "1.2.0", false},
		{"version", "source = \"example/label/null\"\nversion = \"~> 1.1\"", "registry.terraform.io/example/label/null", "1.2.0", true},
		{"stale version", "source = \"example/label/null\"\nversion = \"~> 2.0\"", "registry.terraform.io/example/label/null", "1.2.0", false},
		{"github", `source = "github.com/example/label?ref=v1"`, git + "?ref=v1", "", true},
		{"github submodule", `source = "github.com/example/label//sub?ref=v1"`, git + "//sub?ref=v1", "", true},
		{"github suffix", `source = "github.com/example/label.git"`, git, "", true},
		{"stale ref", `source = "github.com/example/label?ref=v2"`, git + "?ref=v1", "", false},
		{"git", `source = "git::https://example.com/label.git?ref=v1"`, "git::https://example.com/label.git?ref=v1", "", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, ".terraform", "modules", "label")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			manifest := `{"Modules":[{"Key":"label","Source":"` + test.source + `","Version":"` + test.version + `","Dir":".terraform/modules/label"}]}`
			for file, content := range map[string]string{
				filepath.Join(root, "main.tf"):                               "module \"label\" {\n" + test.call + "\n}\n",
				filepath.Join(dir, "main.tf"):                                "output \"x\" { value = local.missing }\noutput \"y\" { value = try(1) }\n",
				filepath.Join(root, ".terraform", "modules", "modules.json"): manifest,
			} {
				if err := os.WriteFile(file, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			want := "TFCK_MODULE"
			if test.found {
				want = "TFCK_REFERENCE"
			}
			r, err := Analyze(t.Context(), Options{Root: root})
			if err != nil || len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != want {
				t.Fatalf("got %+v, want %s", r.Diagnostics, want)
			}
		})
	}
}
