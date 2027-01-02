package analysis

import (
	"os"
	"path/filepath"
	"testing"
)

// An omitted input is fine as long as the resource that needs it is not created.
func TestNullInUncertainInstance(t *testing.T) {
	const call = "module \"m\" {\n  source = \"./child\"\n  on     = var.on\n}\nvariable \"on\" { type = bool }\n"
	child := func(count, value string) string {
		return "variable \"on\" { type = bool }\nvariable \"backend\" {\n  type    = string\n  default = null\n}\ndata \"terraform_remote_state\" \"s\" {\n  count   = " + count + "\n  " + value + "\n}\n"
	}
	for _, tc := range []struct{ count, value, want string }{
		{"var.on ? 1 : 0", "backend = var.backend", "warning"},
		{"1", "backend = var.backend", "error"},
		{"var.on ? 1 : 0", "workspace = \"x\"", "error"},
	} {
		opt := childSnapshot(t, call)
		opt.Files["child/main.tf"] = []byte(child(tc.count, tc.value))
		got := ""
		for _, d := range check(t, opt).Diagnostics {
			if d.Code == "TFCK-V002" {
				got = d.Severity
			}
		}
		if got != tc.want {
			t.Errorf("count = %s, %s: %q, want %q", tc.count, tc.value, got, tc.want)
		}
	}
}

// Terraform reads a link like the file that it points to.
func TestLinkedFiles(t *testing.T) {
	root := filepath.Join(t.TempDir(), "fixtures", "one")
	shared := filepath.Join(filepath.Dir(root), "shared")
	for _, dir := range []string{root, shared} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, text := range map[string]string{
		filepath.Join(root, "main.tf"):                "output \"o\" { value = var.linked + [1][var.index] }\n",
		filepath.Join(shared, "variables.tf"):         "variable \"linked\" { type = number }\nvariable \"index\" { type = number }\n",
		filepath.Join(shared, "terraform.tfvars"):     "linked = 1\nindex = 5\n",
		filepath.Join(shared, "directory.tf", "x.tf"): "",
	} {
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{"variables.tf": "../shared/variables.tf", "terraform.tfvars": "../shared/terraform.tfvars", "missing.tf": "../shared/none.tf", "directory.tf": "../shared/directory.tf"} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Skip("symlinks unavailable")
		}
	}
	for _, concrete := range []bool{false, true} {
		r := check(t, Options{Root: root, Concrete: concrete})
		want := 0
		if concrete {
			want = 1 // The linked value is out of range.
		}
		if r.Errors != want {
			t.Errorf("concrete %v: %+v", concrete, r.Diagnostics)
		}
	}
}
