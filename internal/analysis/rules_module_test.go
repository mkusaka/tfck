package analysis

import (
	"strings"
	"testing"
)

// Which depends_on entries Terraform 1.15.0 validates.
func TestDependsOnEntries(t *testing.T) {
	const src = `variable "v" { default = { a = 1 } }
locals { l = { a = 1 } }
resource "terraform_data" "b" {}
resource "terraform_data" "n" { count = 1 }
data "terraform_remote_state" "r" { backend = "local" }
module "m" { source = "./m" }
resource "terraform_data" "a" {
  depends_on = %s
}
`
	for _, tc := range []struct {
		depends string
		valid   bool
	}{
		{`[terraform_data.b]`, true},
		{`[terraform_data.n[0]]`, true},
		{`[resource.terraform_data.b]`, true},
		{`[module.m]`, true},
		{`[module.m.out]`, true},
		{`[var.v]`, true},
		{`[local.l]`, true},
		{`[terraform_data.b.input]`, false},
		{`[terraform_data.n[0].input]`, false},
		{`[each.key]`, false},
		{`[count.index]`, false},
		{`[terraform_data]`, false},
		{`["a"]`, false},
		{`terraform_data.b`, false},
		{`[var.v.a]`, false},
		{`[var.v[0]]`, false},
		{`[local.l.a]`, false},
		{`[path.module]`, true},
		{`[terraform.workspace]`, true},
		{`[var.nope]`, false},
		{`[terraform_data.nope]`, false},
		{`[module.m.out.a]`, false},
		{`[module.m[0]]`, true},
		{`[data.terraform_remote_state.r]`, true},
		{`[data.terraform_remote_state.r.outputs]`, false},
		{`[resource.terraform_data]`, false},
	} {
		opt := withFiles(t, snapshot(t, strings.Replace(src, "%s", tc.depends, 1)), map[string]string{"m/main.tf": `output "out" { value = { a = 1 } }`})
		r := check(t, opt)
		if (r.Errors == 0) != tc.valid {
			t.Errorf("%s: want valid %t, got %+v", tc.depends, tc.valid, r.Diagnostics)
		}
	}
}

// Names are unique per kind, and every block that Terraform keys by name is
// reported once.
func TestDuplicateDeclarations(t *testing.T) {
	for _, block := range []string{
		"variable \"x\" {}", "output \"x\" { value = 1 }", "locals { x = 1 }", "resource \"terraform_data\" \"x\" {}",
		"module \"x\" { source = \"./m\" }", "check \"x\" {\n assert {\n condition = true\n error_message = \"m\"\n }\n }",
	} {
		opt := withFiles(t, snapshot(t, block), map[string]string{"m/main.tf": ""})
		opt.Files["other.tf"] = []byte("\n" + block)
		var got []string
		for _, d := range check(t, opt).Diagnostics {
			if d.Code == "TFCK_DUPLICATE" {
				if len(d.Related) != 1 || d.Related[0].File == d.Range.File {
					t.Error(d)
				}
				got = append(got, d.Code)
			}
		}
		if len(got) != 1 {
			t.Errorf("%s: %v", block, check(t, opt).Diagnostics)
		}
	}
	for _, block := range []string{"check \"1x\" {}", "variable \"1x\" {}", "locals { x = 1 }\nresource \"terraform_data\" \"a b\" {}"} {
		if got := found(t, snapshot(t, block), "TFCK_NAME"); got == "" {
			t.Error(block, check(t, snapshot(t, block)).Diagnostics)
		}
	}
}

// The configuration is what is on disk with the open buffers over it.
func TestModuleFilesAndDirectories(t *testing.T) {
	bad := "locals { a = var.nope }"
	const call = "module \"m\" { source = \"./m\" }"
	for _, tc := range []struct {
		name   string
		disk   map[string]string
		buffer map[string][]byte
		want   string
	}{
		{"file on disk", map[string]string{"m/a.tf": bad}, nil, "TFCK_REFERENCE 1"},
		{"buffer replaces the file", map[string]string{"m/a.tf": bad}, map[string][]byte{"m/a.tf": []byte("")}, ""},
		{"closed buffer deletes it", map[string]string{"m/a.tf": bad, "m/b.tf": ""}, map[string][]byte{"m/a.tf": nil}, ""},
		{"unsaved directory", nil, map[string][]byte{"m/a.tf": []byte(bad)}, "TFCK_REFERENCE 1"},
		{"other files", map[string]string{"m/a.txt": bad, "m/b.tf": "", "m/d.tf/x.tf": bad}, map[string][]byte{"m/c.txt": []byte(bad), "m/sub/a.tf": []byte(bad)}, ""},
		{"missing directory", nil, nil, "TFCK_MODULE 1"},
	} {
		opt := snapshot(t, call)
		for name, content := range tc.disk {
			opt = withFiles(t, opt, map[string]string{name: content})
			delete(opt.Files, name)
		}
		for name, content := range tc.buffer {
			opt.Files[name] = content
		}
		if got := found(t, opt); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
	for source, want := range map[string]string{
		"./": "TFCK_CYCLE", "example/remote/aws": "TFCK_MODULE",
	} {
		r := check(t, snapshot(t, "module \"m\" { source = \""+source+"\" }"))
		if len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != want {
			t.Error(source, r.Diagnostics)
		}
	}
	// A similar directory is suggested for a misspelled source.
	opt := withFiles(t, snapshot(t, "module \"m\" { source = \"./netwrok\" }"), map[string]string{"network/main.tf": ""})
	if d := check(t, opt).Diagnostics; len(d) != 1 || d[0].Suggestion != "./network" {
		t.Error(d)
	}
}

// The outputs of a single module instance keep their types for later checks.
func TestModuleOutputTypes(t *testing.T) {
	const child = "variable \"v\" {\n type = number\n default = 1\n}\noutput \"n\" { value = var.v }\n"
	const src = "module \"m\" { source = \"./m\" }\nlocals { a = module.m.n.nope }"
	opt := withFiles(t, snapshot(t, src), map[string]string{"m/main.tf": child})
	if got := found(t, opt); got != "TFCK_EXPRESSION 2" {
		t.Error(got)
	}
}
