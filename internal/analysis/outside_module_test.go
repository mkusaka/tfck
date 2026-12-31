package analysis

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOutsideLocalModules(t *testing.T) {
	root := filepath.Join(t.TempDir(), "envs", "prod")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	opt := Options{Root: root, Trace: true, Query: "module.parent.value", Files: map[string][]byte{
		"main.tf": []byte(`module "parent" { source = "../.." }
variable "n" { type = number }
module "invalid" {
 source = "../../modules/invalid"
 count = var.n
}`),
		"../../main.tf": []byte(`module "x" { source = "./modules/x" }
output "value" { value = module.x.value }`),
		"../../modules/x/main.tf": []byte(`module "y" { source = "../y" }
output "value" { value = module.y.value }`),
		"../../modules/y/main.tf":       []byte(`output "value" { value = try("ok", "unused") }`),
		"../../modules/invalid/main.tf": []byte(`output "bad" { value = var.missing }`),
		"../../modules/y/inputs.tfvars": []byte(`broken input must not be loaded`),
		"../../modules/y/ignored.txt":   []byte(`broken text must not be loaded`),
	}}
	r := check(t, opt)
	if r.Errors != 1 || !r.Answer.Known || r.Answer.Type != "string" {
		t.Fatal(r.Diagnostics, r.Answer)
	}
	want := map[string]string{"TFCK_TRY": "../../modules/y/main.tf", "TFCK_REFERENCE": "../../modules/invalid/main.tf"}
	for _, d := range r.Diagnostics {
		if file := want[d.Code]; file != "" {
			if d.Range.File != file || d.Code == "TFCK_REFERENCE" && d.Certainty != "possible" {
				t.Fatal(d)
			}
			delete(want, d.Code)
		} else if d.Code != "TFCK_COUNT" {
			t.Fatal(d)
		}
	}
	if len(want) != 0 {
		t.Fatal(want)
	}
	opt.Files["../../modules/y/main.tf"] = []byte(`module "loop" { source = "../../envs/prod" }
output "value" { value = "ok" }`)
	r = check(t, opt)
	for _, d := range r.Diagnostics {
		if d.Code == "TFCK_CYCLE" && d.Range.File == "../../modules/y/main.tf" && r.Errors == 2 {
			return
		}
	}
	t.Fatal(r.Diagnostics)
}

func TestOutsideModuleBoundaries(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	for _, dir := range []string{"root", "child", "root/.terraform/modules/package/entry", "root/.terraform/modules/package/peer"} {
		if err := os.MkdirAll(filepath.Join(base, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(base, "child"), filepath.Join(base, "alias")); err != nil {
		t.Skip("symlinks unavailable")
	}
	for name, src := range map[string]string{
		"root/main.tf": `module "safe" { source = "../child" }
module "alias" { source = "../alias" }
module "remote" { source = "demo/demo/null" }
module "untrusted" { source = "demo/escape/null" }
module "virtual_alias" { source = "../alias/virtual" }`,
		"child/main.tf": `output "ok" { value = "ok" }`,
		"root/.terraform/modules/package/entry/main.tf": `module "peer" { source = "../peer" }`,
		"root/.terraform/modules/package/peer/main.tf": `output "bad" { value = var.missing }
output "advice" { value = try("ok", "unused") }
module "escape" { source = "../../../../../child" }`,
		"root/.terraform/modules/modules.json": `{"Modules":[{"Key":"remote","Source":"demo/demo/null","Dir":".terraform/modules/package/entry"},{"Key":"untrusted","Source":"demo/escape/null","Dir":"../child"}]}`,
	} {
		if err := os.WriteFile(filepath.Join(base, name), []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
	}
	r := check(t, Options{Root: root, Files: map[string][]byte{"../alias/virtual/main.tf": []byte(`output "bad" { value = var.missing }`)}})
	if r.Errors != 1 || r.Deferred != 4 || len(r.Diagnostics) != 5 || r.Diagnostics[0].Range.File != ".terraform/modules/package/peer/main.tf" {
		t.Fatal(r.Diagnostics)
	}
	for i, line := range []int{3, 2, 4, 5} {
		if d := r.Diagnostics[i+1]; d.Code != "TFCK_MODULE" || d.Range.Line != line {
			t.Fatal(d)
		}
	}
}

func TestOutsideModuleFileFunctions(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	for name, content := range map[string]string{
		"root/main.tf": `module "child" { source = "../child" }
output "outside" { value = file("../child/message.txt") }`,
		"root/message.txt": "fixture",
		"child/main.tf": `output "value" {
 value = file("${path.module}/message.txt") == file("${path.root}/message.txt") && core::fileexists("${path.module}/message.txt") && !fileexists("${path.module}/missing.txt") && filebase64("${path.module}/message.txt") == base64encode("fixture") && templatefile("${path.module}/content.tftpl", { dir = path.module }) == "fixture" && length(fileset(path.module, "*.txt")) == 1 && path.module == "../child" && path.root == "."
}
output "outside" { value = file("${path.module}/../private.txt") }
output "symlink" { value = file("${path.module}/link") }`,
		"child/message.txt":   "fixture",
		"child/content.tftpl": `${file("${dir}/message.txt")}`,
		"private.txt":         "unrelated",
	} {
		path := filepath.Join(base, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(base, "private.txt"), filepath.Join(base, "child", "link")); err != nil {
		t.Skip("symlinks unavailable")
	}
	for query, known := range map[string]bool{"module.child.value": true, "module.child.outside": false, "module.child.symlink": false, "output.outside": false} {
		if query == "output.outside" {
			query = `file("../child/message.txt")`
		}
		r := check(t, Options{Root: root, Query: query, Trace: true})
		if r.Errors != 0 || r.Deferred != 0 || r.Answer.Known != known {
			t.Fatal(query, r.Diagnostics, r.Answer)
		}
	}
}
