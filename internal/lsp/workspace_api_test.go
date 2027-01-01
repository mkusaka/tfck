package lsp

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/pattern"
	"github.com/mkusaka/tfck/internal/selector"
)

var apiFixture = map[string]string{
	"main.tf": `terraform {
  required_providers {
    cloud = { source = "registry.terraform.io/acme/cloud" }
  }
  backend "local" {}
}

# The size.
// In units.
variable "size" {
  type    = number
  default = 2
}

variable "token" {
  sensitive = true
  default   = "hunter2"
}

variable "self" {
  type = string
  validation {
    condition     = var.self != ""
    error_message = "empty"
  }
}

locals {
  b     = local.a
  a     = var.size
  used  = "é😀"
  tags  = { env = "dev", "n.m" = 1 }
}

resource "cloud_server" "web" {
  name  = local.used
  count = 2
  dynamic "disk" {
    for_each = [1]
    content {
      size = disk.value
    }
  }
  timeouts { create = "1m" }
}

data "cloud_image" "img" {
  name = "x"
}

provider "cloud" {
  alias = "east"
}

module "reg" {
  source = "hashicorp/consul/aws//sub"
  version = "1.2.3"
}

module "child" {
  source = "./child"
  in     = local.b
  spare  = local.spare
}

locals { spare = 1 }

output "name" { value = cloud_server.web[0].name }

output "secret" {
  description = " Hidden. "
  sensitive   = true
  value       = var.token
}
`,
	"child/main.tf": `variable "in" { default = 1 }
variable "spare" {}
variable "unset" { default = 3 }
output "read" { value = var.in }
output "lost" { value = var.unset }
`,
	"prod.tfvars": `# prod
size = 3

self = "a"
`,
}

func openFixture(t *testing.T, files map[string]string) (string, func() *Workspace) {
	t.Helper()
	root, _ := workspaceFixture(t, files)
	var dirs []string
	for name := range files {
		if dir := filepath.Join(root, filepath.Dir(name)); isConfig(filepath.Base(name)) && !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	slices.Sort(dirs)
	return root, func() *Workspace {
		return OpenWorkspace(t.Context(), root, dirs, dirs, func(string) bool { return true })
	}
}

func selected(s *Symbol) string {
	out := fmt.Sprintf("%s %s %q %s %s-%d", s.Address, s.Kind, s.Name, s.Module, s.Place, s.EndLine)
	for _, field := range [][2]string{{"type", s.Type}, {"default", s.Default}, {"value", s.Value}, {"docs", s.Docs}, {"url", s.URL}} {
		if field[1] != "" {
			out += fmt.Sprintf(" %s=%q", field[0], field[1])
		}
	}
	for _, r := range s.References {
		out += " @" + r.String()
	}
	return out
}

func hitLine(h Hit) string {
	out := fmt.Sprintf("%s:%d:%d-%d:%d", h.File, h.Range.Start.Line, h.Range.Start.Column, h.Range.End.Line, h.Range.End.Column)
	if h.In != "" {
		out += " in " + h.In
	}
	for _, s := range h.Symbols {
		out += " " + s.Address
	}
	return out
}

func changeLines(c Changes, err error) string {
	var out []string
	for _, e := range c.Edits {
		out = append(out, fmt.Sprintf("%s %q>%q", e.Place, e.Old, e.New))
	}
	for _, p := range c.Skipped {
		out = append(out, "skipped "+p.String())
	}
	if c.From != "" {
		out = append(out, "move "+c.From+" "+c.To)
	}
	if err != nil {
		out = append(out, "error: "+err.Error())
	}
	return strings.Join(out, "\n")
}

func equalText(t *testing.T, name, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s:\n got %s\nwant %s", name, got, want)
	}
}

func runSelect(t *testing.T, root string, w *Workspace, kind, text string) string {
	t.Helper()
	var q Query
	var err error
	switch kind {
	case "sel":
		q.Selector, err = selector.Parse(text)
	case "pat":
		q.Pattern, err = pattern.Parse(text)
	default:
		var ok bool
		if q, ok = ParsePosition(filepath.Join(root, text)); !ok {
			t.Fatal("no position", text)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	s, err := w.Select(q, true)
	var out []string
	for _, h := range s.Hits {
		out = append(out, hitLine(h))
	}
	if err != nil {
		out = append(out, "error: "+err.Error())
	}
	return strings.Join(out, "\n")
}

func runChange(t *testing.T, w *Workspace, kind, text, to string) (Changes, error) {
	t.Helper()
	var q Query
	var err error
	if kind == "rewrite" || kind == "delpat" {
		q.Pattern, err = pattern.Parse(text)
	} else {
		q.Selector, err = selector.Parse(text)
	}
	if err != nil {
		t.Fatal(err)
	}
	switch kind {
	case "rewrite":
		return w.Rewrite(q, to)
	case "rename":
		return w.Rename(q, to)
	}
	return w.Delete(q)
}

func TestWorkspaceSymbols(t *testing.T) {
	_, open := openFixture(t, apiFixture)
	s, err := open().Select(Query{All: true}, true)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, h := range s.Hits {
		for _, x := range h.Symbols {
			got = append(got, selected(x))
		}
	}
	want := []string{
		"var.size variable \"size\" . main.tf:10:11-13 type=\"number\" default=\"2\" docs=\"The size.\\nIn units.\" @main.tf:30:15 @prod.tfvars:2:1",
		"var.token variable \"token\" . main.tf:15:11-18 @main.tf:73:21",
		"var.self variable \"self\" . main.tf:20:11-26 type=\"string\" @main.tf:23:25 @prod.tfvars:4:1",
		"local.b local \"b\" . main.tf:29:3-29 value=\"local.a\" @main.tf:62:18",
		"local.a local \"a\" . main.tf:30:3-30 value=\"var.size\" @main.tf:29:17",
		"local.used local \"used\" . main.tf:31:3-31 value=\"é😀\" @main.tf:36:17",
		"local.tags local \"tags\" . main.tf:32:3-32 value=\"{ env = \\\"dev\\\", \\\"n.m\\\" = 1 }\"",
		"cloud_server.web resource \"web\" . main.tf:35:26-45 url=\"https://registry.terraform.io/providers/acme/cloud/latest/docs/resources/server\" @main.tf:68:38",
		"data.cloud_image.img data \"img\" . main.tf:47:21-49 url=\"https://registry.terraform.io/providers/acme/cloud/latest/docs/data-sources/image\"",
		"provider.cloud.east provider \"east\" . main.tf:52:12-53",
		"module.reg module \"reg\" . main.tf:55:9-58 url=\"https://registry.terraform.io/modules/hashicorp/consul/aws/1.2.3\"",
		"module.child module \"child\" . main.tf:60:9-64",
		"local.spare local \"spare\" . main.tf:66:10-66 value=\"1\" @main.tf:63:18",
		"output.name output \"name\" . main.tf:68:9-68 value=\"cloud_server.web[0].name\"",
		"output.secret output \"secret\" . main.tf:70:9-74 docs=\"Hidden.\"",
		"var.in variable \"in\" child child/main.tf:1:11-1 default=\"1\" @child/main.tf:4:29 @main.tf:62:3",
		"var.spare variable \"spare\" child child/main.tf:2:11-2 @main.tf:63:3",
		"var.unset variable \"unset\" child child/main.tf:3:11-3 default=\"3\" @child/main.tf:5:29",
		"output.read output \"read\" child child/main.tf:4:9-4 value=\"var.in\"",
		"output.lost output \"lost\" child child/main.tf:5:9-5 value=\"var.unset\""}
	equalText(t, "symbols", strings.Join(got, "\n"), strings.Join(want, "\n"))
}

func TestWorkspaceSelect(t *testing.T) {
	root, open := openFixture(t, apiFixture)
	for _, tc := range []struct{ kind, text, want string }{
		{"sel", "disk", "main.tf:37:2-42:3 cloud_server.web.disk"},
		{"sel", "content", "main.tf:39:4-41:5 cloud_server.web.disk.content"},
		{"sel", "cloud_server", "main.tf:34:0-44:1 cloud_server.web"},
		{"sel", "variable[sensitive=true]", "main.tf:14:0-17:1 var.token"},
		{"sel", "local[@name=a]", "main.tf:29:2-29:18 local.a"},
		{"sel", "resource[timeouts.create=1m]", "main.tf:34:0-44:1 cloud_server.web"},
		{"sel", "*[@type=cloud_server]", "main.tf:34:0-44:1 cloud_server.web"},
		{"sel", "dynamic[size]", "main.tf:37:2-42:3 cloud_server.web.disk"},
		{"sel", "local[value.env=dev]", "main.tf:31:2-31:36 local.tags"},
		{"sel", "*:unused", "main.tf:19:0-25:1 var.self\nmain.tf:31:2-31:36 local.tags\nmain.tf:46:0-48:1 data.cloud_image.img\nmain.tf:65:9-65:18 local.spare\nchild/main.tf:1:0-1:19 var.spare\nchild/main.tf:3:0-3:32 output.read\nchild/main.tf:4:0-4:35 output.lost"},
		{"sel", "locals", "error: nothing matches"},
		{"pat", "local.used", "main.tf:35:10-35:20 in cloud_server.web local.used"},
		{"pat", "cloud_server.web[0].name", "main.tf:67:24-67:48 in output.name cloud_server.web"},
		{"pat", "size = $V", "main.tf:40:6-40:23 in cloud_server.web.disk.content\nprod.tfvars:1:0-1:8 var.size"},
		{"pat", "name = $V", "main.tf:35:2-35:20 in cloud_server.web local.used\nmain.tf:47:2-47:12 in data.cloud_image.img"},
		{"pat", "var.$N", "main.tf:22:20-22:28 in var.self.validation var.self\nmain.tf:29:10-29:18 in local.a var.size\nmain.tf:72:16-72:25 in output.secret var.token\nchild/main.tf:3:24-3:30 in output.read var.in\nchild/main.tf:4:24-4:33 in output.lost var.unset"},
		{"pat", "dynamic $N { $$$ }", "main.tf:37:2-42:3 cloud_server.web.disk"},
		{"pat", "resource $T $N { $$$ }", "main.tf:34:0-44:1 cloud_server.web"},
		{"at", "main.tf:1:1", "main.tf:0:0-5:1 terraform"},
		{"at", "main.tf:30:1", "main.tf:29:2-29:18 local.a"},
		{"at", "main.tf:30:13", "main.tf:9:0-12:1 var.size"},
		{"at", "main.tf:36:11", "main.tf:30:2-30:14 local.used"},
		{"at", "main.tf:40:7", "main.tf:39:4-41:5 cloud_server.web.disk.content"},
		{"at", "main.tf:44:14", "main.tf:43:2-43:28 cloud_server.web.timeouts"},
		{"at", "main.tf:62:3", "child/main.tf:0:0-0:29 var.in"},
		{"at", "main.tf:27:5", "error: nothing matches"},
		{"at", "main.tf:999:1", "error: nothing matches"},
		{"at", "prod.tfvars:2:1", "main.tf:9:0-12:1 var.size"}} {
		equalText(t, tc.kind+" "+tc.text, runSelect(t, root, open(), tc.kind, tc.text), tc.want)
	}
}

// Edits that are planned are also applied: a second run finds nothing left, and
// the stale plan is refused.
func TestWorkspaceChanges(t *testing.T) {
	_, open := openFixture(t, apiFixture)
	for _, tc := range []struct{ kind, text, to, want string }{
		{"rewrite", "local.used", "local.other", "main.tf:36:11 \"local.used\">\"local.other\""},
		{"rewrite", "name = $V", "title = $V", "main.tf:36:3 \"name  = local.used\">\"title = local.used\"\nmain.tf:48:3 \"name = \\\"x\\\"\">\"title = \\\"x\\\"\""},
		{"rewrite", "local.used", "local.used", ""},
		{"rewrite", "local.used", "(", "main.tf:36:11 \"local.used\">\"(\"\nerror: main.tf:36:11 would no longer be valid: Unbalanced parentheses"},
		{"rewrite", "nothing_here", "x", "error: nothing matches"},
		{"rename", "variable[@name=size]", "length", "main.tf:10:11 \"size\">\"length\"\nmain.tf:30:15 \"size\">\"length\"\nprod.tfvars:2:1 \"size\">\"length\""},
		{"rename", "variable[@name=size]", "size", ""},
		{"rename", "variable[@name=size]", "self", "error: main.tf:10:1: \"self\" is not a valid identifier or is already taken"},
		{"rename", "variable[@name=size]", "a b", "error: main.tf:10:1: \"a b\" is not a valid identifier or is already taken"},
		{"rename", "variable", "v", "error: var.size and var.token would both be named v"},
		{"rename", "local[@name=a]", "x_$NAME", "main.tf:29:17 \"a\">\"x_a\"\nmain.tf:30:3 \"a\">\"x_a\""},
		{"rename", "cloud_server", "app", "main.tf:35:26 \"web\">\"app\"\nmain.tf:68:38 \"web\">\"app\"\nmain.tf:75:1 \"\">\"\\nmoved {\\n  from = cloud_server.web\\n  to   = cloud_server.app\\n}\\n\""},
		{"rename", "provider", "west", "main.tf:52:12 \"east\">\"west\""},
		{"rename", "disk", "d", "error: main.tf:38:3 has no name to change"},
		{"rename", "terraform", "d", "error: main.tf:1:1 has no name to change"},
		{"rename", "variable[@name=nothing]", "d", "error: nothing matches"},
		{"delete", "variable[@name=size]", "", "error: still in use:\n  main.tf:30:15 refers to var.size"},
		{"delete", "variable[@name=self]", "", "main.tf:20:1 \"variable \\\"self\\\" {\\n  type = string\\n  validation {\\n    condition     = var.self != \\\"\\\"\\n    error_message = \\\"empty\\\"\\n  }\\n}\\n\\n\">\"\"\nprod.tfvars:4:1 \"self = \\\"a\\\"\\n\">\"\""},
		{"delete", "local[@name=b]", "", "error: still in use:\n  main.tf:62:18 refers to local.b"},
		{"delete", "data", "", "main.tf:47:1 \"data \\\"cloud_image\\\" \\\"img\\\" {\\n  name = \\\"x\\\"\\n}\\n\\n\">\"\""},
		{"delete", "disk", "", "main.tf:38:1 \"  dynamic \\\"disk\\\" {\\n    for_each = [1]\\n    content {\\n      size = disk.value\\n    }\\n  }\\n\">\"\""},
		{"delete", "timeouts", "", "main.tf:44:1 \"  timeouts { create = \\\"1m\\\" }\\n\">\"\""},
		{"delete", "output", "", "child/main.tf:4:1 \"output \\\"read\\\" { value = var.in }\\n\">\"\"\nchild/main.tf:5:1 \"output \\\"lost\\\" { value = var.unset }\\n\">\"\"\nmain.tf:68:1 \"output \\\"name\\\" { value = cloud_server.web[0].name }\\n\\n\">\"\"\nmain.tf:70:1 \"output \\\"secret\\\" {\\n  description = \\\" Hidden. \\\"\\n  sensitive   = true\\n  value       = var.token\\n}\\n\">\"\""},
		{"delete", "resource", "", "error: still in use:\n  main.tf:68:38 refers to cloud_server.web"},
		{"delete", "module[@name=child]", "", "main.tf:60:1 \"module \\\"child\\\" {\\n  source = \\\"./child\\\"\\n  in     = local.b\\n  spare  = local.spare\\n}\\n\\n\">\"\""},
		{"delete", "nothing", "", "error: nothing matches"},
		{"delpat", "count = $V", "", "main.tf:37:1 \"  count = 2\\n\">\"\""},
		{"delpat", "resource $T $N { $$$ }", "", "error: still in use:\n  main.tf:68:38 refers to cloud_server.web"},
		{"delpat", "var.size", "", "error: main.tf:30:11 is not a block or an argument in HCL syntax"},
		{"delpat", "timeouts {}", "", "error: nothing matches"}} {
		equalText(t, tc.kind+" "+tc.text+" "+tc.to, changeLines(runChange(t, open(), tc.kind, tc.text, tc.to)), tc.want)
	}
	for _, tc := range []struct{ kind, text, to string }{
		{"rewrite", "local.used", "local.other"},
		{"rename", "cloud_server", "app"},
		{"delete", "variable[@name=self]", ""},
		{"delete", "output", ""},
	} {
		root, open := openFixture(t, apiFixture)
		plan, err := runChange(t, open(), tc.kind, tc.text, tc.to)
		if err != nil {
			t.Fatal(err)
		}
		// The result is each file with exactly the planned texts replaced.
		if err := os.Chmod(filepath.Join(root, "main.tf"), 0640); err != nil {
			t.Fatal(err)
		}
		texts := maps.Clone(apiFixture)
		for _, e := range slices.Backward(plan.Edits) {
			lines := strings.SplitAfter(texts[e.File], "\n")
			at := len(strings.Join(lines[:e.Line-1], "")) + len(string([]rune(lines[e.Line-1])[:e.Column-1]))
			if !strings.HasPrefix(texts[e.File][at:], e.Old) {
				t.Fatal(tc, "no such text", e)
			}
			texts[e.File] = texts[e.File][:at] + e.New + texts[e.File][at+len(e.Old):]
		}
		if err := plan.Write(); err != nil {
			t.Fatal(tc, err)
		}
		for name, want := range texts {
			b, err := os.ReadFile(filepath.Join(root, name))
			if err != nil {
				t.Fatal(err)
			}
			equalText(t, name, string(b), want)
		}
		if info, err := os.Stat(filepath.Join(root, "main.tf")); err != nil || info.Mode().Perm() != 0640 {
			t.Error(tc, "mode", err)
		}
		again, err := runChange(t, open(), tc.kind, tc.text, tc.to)
		// A renamed resource still matches its type, with the name it has.
		if len(again.Edits) != 0 || tc.kind != "rename" && !errors.Is(err, errNothing) {
			t.Error(tc, "again", changeLines(again, err))
		}
		for name := range apiFixture {
			b, err := os.ReadFile(filepath.Join(root, name))
			if err != nil || parse(name, newDocument(string(b))) == nil {
				t.Fatal(name, err)
			}
			if _, ds := hclsyntax.ParseConfig(b, name, hcl.InitialPos); ds.HasErrors() {
				t.Error(tc, name, ds)
			}
		}
		if err := plan.Write(); err == nil || !strings.HasSuffix(err.Error(), "changed in the meantime") {
			t.Error(tc, "stale plan:", err)
		}
	}
}

func TestWorkspaceMove(t *testing.T) {
	root, open := openFixture(t, apiFixture)
	from, to := filepath.Join(root, "child"), filepath.Join(root, "mods", "c")
	for _, tc := range []struct{ from, to, want string }{
		{from + "x", to, "the path to move does not exist"},
		{from, filepath.Join(root, "main.tf"), "the new path already exists"},
	} {
		if _, err := open().Move(tc.from, tc.to); err == nil || err.Error() != tc.want {
			t.Error(err, tc.want)
		}
	}
	plan, err := open().Move(from, to)
	equalText(t, "move", changeLines(plan, err), "main.tf:61:13 \"./child\">\"./mods/c\"\nmove child mods/c")
	if err := plan.Write(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "main.tf"))
	if err != nil || string(b) != strings.Replace(apiFixture["main.tf"], "./child", "./mods/c", 1) {
		t.Error(err, string(b))
	}
	b, err = os.ReadFile(filepath.Join(to, "main.tf"))
	if err != nil || string(b) != apiFixture["child/main.tf"] {
		t.Error(err, string(b))
	}
	if _, err := os.Stat(from); !os.IsNotExist(err) {
		t.Error("the old directory is still there", err)
	}
}

func TestHitJSON(t *testing.T) {
	root, open := openFixture(t, map[string]string{"main.tf": "locals {\n  é = \"😀\"\n  x = [é, max(1, 2)] # é\n}\n"})
	q, err := pattern.Parse("max($$$A)")
	if err != nil {
		t.Fatal(err)
	}
	s, err := open().Select(Query{Pattern: q}, false)
	if err != nil || len(s.Hits) != 1 || !slices.Equal(s.Dirs, []string{root}) {
		t.Fatal(s, err)
	}
	got, err := json.Marshal(s.Hits[0])
	if err != nil {
		t.Fatal(err)
	}
	equalText(t, "hit", string(got), `{"text":"max(1, 2)","range":{"byteOffset":{"start":34,"end":43},"start":{"line":2,"column":10},"end":{"line":2,"column":19}},"file":"main.tf","lines":"  x = [é, max(1, 2)] # é","charCount":{"leading":10,"trailing":5},"language":"Hcl","metaVariables":{"single":{},"multi":{"A":[{"text":"1","range":{"byteOffset":{"start":38,"end":39},"start":{"line":2,"column":14},"end":{"line":2,"column":15}}},{"text":"2","range":{"byteOffset":{"start":41,"end":42},"start":{"line":2,"column":17},"end":{"line":2,"column":18}}}]},"transformed":{}},"in":"local.x"}`)
	path := filepath.Join(root, "main.tf")
	for _, tc := range []struct {
		at   [4]int
		want bool
	}{
		{[4]int{3, 11, 3, 20}, true},
		{[4]int{3, 11, 3, 11}, true}, // An empty range inside.
		{[4]int{1, 1, 9, 1}, true},
		{[4]int{3, 7, 3, 11}, false}, // Ends where the code starts.
		{[4]int{3, 20, 3, 22}, false},
	} {
		if got := s.Overlaps(path, tc.at[0], tc.at[1], tc.at[2], tc.at[3]); got != tc.want {
			t.Error("overlaps", tc.at, got)
		}
	}
	if s.Overlaps(path+"x", 1, 1, 9, 1) {
		t.Error("overlaps another file")
	}
}

func TestUnused(t *testing.T) {
	root, open := openFixture(t, unusedFixture)
	got := map[string]map[string]string{}
	for dir, found := range open().Unused() {
		got[relative(root, dir)] = found
	}
	want := map[string]map[string]string{
		"live": {
			"local.dead": "local.dead is never used: it only goes to local.pass, which is not used either",
			"local.pass": "local.pass is never used",
		},
		"modules/keyed": {
			"output.y": "No caller in this repository reads output.y",
		},
		"modules/orphan": {
			"":        "Nothing in this repository calls this module, unlike others next to it",
			"local.a": "local.a is never used",
		},
		"modules/used": {
			"output.z": "No caller in this repository reads output.z",
			"var.b":    "No caller in this repository sets var.b, so it always has its default",
		},
		"shared/json": {
			"output.o": "No caller in this repository reads output.o",
			"var.v":    "No caller in this repository sets var.v, so it always has its default",
		}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
}

var unusedFixture = map[string]string{
	"live/main.tf": `module "used" {
  source = "../modules/used"
  a      = local.via
}
module "whole" {
  source = "../modules/whole"
}
module "indexed" {
  source = "../modules/indexed"
  count  = 1
}
module "splat" {
  source = "../modules/splat"
  count  = 1
}
module "keyed" {
  source   = "../modules/keyed"
  for_each = toset(["a"])
}
locals {
  via  = "v"
  dead = "d"
  pass = local.dead
}
output "w" { value = module.whole }
output "i" { value = module.indexed[0] }
output "s" { value = module.splat.* }
output "k" { value = [module.keyed["a[0]"].x, module.used.x] }
`,
	"modules/used/main.tf": `variable "a" {}
variable "b" { default = 1 }
variable "t" { default = 1 }
variable "f" { default = 1 }
variable "required" {}
output "x" { value = [var.a, var.b, var.t, var.f, var.required] }
output "y" { value = 1 }
output "z" { value = 1 }
`,
	"modules/used/x.tfvars": `f = 2
`,
	"modules/used/tests/a.tftest.hcl": `variables {
  t = 2
}
run "r" {
  assert {
    condition     = output.y == 1
    error_message = "m"
  }
}
`,
	"modules/whole/main.tf": `output "x" { value = 1 }
`,
	"modules/indexed/main.tf": `output "x" { value = 1 }
`,
	"modules/splat/main.tf": `output "x" { value = 1 }
`,
	"modules/keyed/main.tf": `output "x" { value = 1 }
output "y" { value = 1 }
`,
	"modules/orphan/main.tf": `locals { a = 1 }
`,
	"modules/provided/main.tf": `provider "cloud" {}
`,
	"modules/locked/main.tf": `output "o" { value = 1 }
`,
	"modules/locked/.terraform.lock.hcl": ``,
	"modules/valued/main.tf": `output "o" { value = 1 }
`,
	"modules/valued/terraform.tfvars": ``,
	"modules/stored/main.tf": `terraform {
  cloud {}
}
`,
	"modules/opaque/main.tf": `locals { a = 1 }
`,
	"modules/opaque/other.tf.json": `{"output":{"o":{"value":"${local.\u0061}"}}}`,
	"jsoncaller/main.tf.json":      `{"module":{"m":{"source":"../shared/json"}}}`,
	"shared/json/main.tf": `variable "v" { default = 1 }
output "o" { value = var.v }
`,
}

// Typed text completes in a new file, or at a position in an existing one.
func TestWorkspaceComplete(t *testing.T) {
	root, open := openFixture(t, apiFixture)
	main := filepath.Join(root, "main.tf")
	inResource := Query{File: main, Line: 38, Column: 1}
	arguments := func(_ string, files map[string][]byte, _ string, _, _ []string) []Argument {
		if len(files) != 1 {
			t.Error("files", files)
		}
		return []Argument{{Name: "zone", Type: "string"}, {Name: "id", Type: "string", Required: true}, {Name: "a", Type: "string"}}
	}
	complete := func(q Query, text string) (string, error) {
		dir := root
		if q.File != "" {
			dir = ""
		}
		candidates, err := open().Complete(q, dir, text, arguments)
		var got []string
		for _, c := range candidates {
			line := c.Text
			if c.Detail != "" {
				line += " (" + c.Detail + ")"
			}
			if c.Docs != "" {
				line += " " + strconv.Quote(c.Docs)
			}
			if c.Declared != nil {
				line += " " + c.Declared.String()
			}
			got = append(got, line)
		}
		return strings.Join(got, "; "), err
	}
	const variables = "self (nullable, required input) main.tf:20:11; size (nullable, explicit null overrides the default) \"The size.\\nIn units.\" main.tf:10:11; token (nullable, explicit null overrides the default) main.tf:15:11"
	const locals = "a main.tf:30:3; b main.tf:29:3; spare main.tf:66:10; tags main.tf:32:3; used main.tf:31:3"
	for _, tc := range []struct {
		query      Query
		text, want string
	}{
		{Query{}, "locals { y = var.", variables},
		{inResource, "x = var.", variables},
		{Query{}, "local.", locals},
		{inResource, "x = local.", locals},
		{Query{}, "module.child.", "lost child/main.tf:5:9; read child/main.tf:4:9"},
		{Query{}, "output \"o\" {\n value = \"${cloud_server.", "web main.tf:35:26"},
		{Query{}, "data.", "cloud_image"},
		{Query{}, "x = local.tags.", "env"},
		{Query{}, "res", "resource"},
		// Arguments with an order come first, the required ones before others.
		{Query{}, "resource \"cloud_server\" \"w\" {\n", "id (required string); a (string); zone (string)"},
		{Query{File: main, Line: 35, Column: 99}, "\n", "id (required string); a (string); zone (string)"},
		{Query{}, "resource \"cloud_server\" \"w\" {\n z", "zone (string)"},
	} {
		got, err := complete(tc.query, tc.text)
		if err != nil || got != tc.want {
			t.Errorf("%v %q: %s %v", tc.query.Line, tc.text, got, err)
		}
	}
	for _, q := range []Query{{File: filepath.Join(root, "prod.tfvars"), Line: 1}, {File: filepath.Join(root, "missing.tf"), Line: 1}} {
		if _, err := complete(q, ""); err == nil || err.Error() != "--complete needs a position in a .tf file" {
			t.Error(q.File, err)
		}
	}
	if _, err := complete(Query{}, "module.reg."); err == nil || err.Error() != "nothing can be suggested here" {
		t.Error("registry module", err)
	}
}

// Deletions that touch stay apart, and paths in tests and moved modules follow
// a rename of both.
func TestEditingEdges(t *testing.T) {
	_, open := openFixture(t, map[string]string{"main.tf": "locals {\n  a = 1\n  b = 2 }\nlocals { c = 3 }\n"})
	plan, err := open().Delete(Query{Selector: must(selector.Parse("local"))})
	if err != nil {
		t.Fatal(err)
	}
	for i, e := range plan.Edits[1:] {
		if e.start < plan.Edits[i].end {
			t.Error("overlap", changeLines(plan, nil))
		}
	}
	if err := plan.Write(); err != nil {
		t.Fatal(err)
	}

	root, p := workspaceFixture(t, map[string]string{
		"app/main.tf":            "module \"lib\" { source = \"../lib\" }\nlocals { s = file(\"${path.module}/data/s\") }\n",
		"app/tests/a.tftest.hcl": "run \"r\" {\n  module {\n    source = \"../lib\"\n  }\n}\n",
		"app/data/s":             "", "lib/main.tf": "",
	})
	move := func(pairs ...string) map[string]string {
		var files []fileChange
		for i := 0; i < len(pairs); i += 2 {
			files = append(files, fileChange{OldURI: fileURI(filepath.Join(root, pairs[i])), NewURI: fileURI(filepath.Join(root, pairs[i+1]))})
		}
		edits, _ := p.renameFiles(files)["changes"].(map[string][]object)
		got := map[string]string{}
		for uri, changed := range edits {
			var texts []string
			for _, e := range changed {
				texts = append(texts, e["newText"].(string))
			}
			slices.Sort(texts)
			got[relative(root, localURIPath(uri))] = strings.Join(texts, " ")
		}
		return got
	}
	// The move of the innermost path wins.
	for _, tc := range []struct {
		pairs []string
		want  map[string]string
	}{
		{[]string{"app/data", "app/other"}, map[string]string{"app/main.tf": "other/s"}},
		{[]string{"app", "x/app", "app/data", "x/data"}, map[string]string{"app/main.tf": "../../lib ../data/s", "app/tests/a.tftest.hcl": "../../lib"}},
		{[]string{"app/data", "x/data", "app", "x/app"}, map[string]string{"app/main.tf": "../../lib ../data/s", "app/tests/a.tftest.hcl": "../../lib"}},
	} {
		if got := move(tc.pairs...); !reflect.DeepEqual(got, tc.want) {
			t.Error(tc.pairs, got)
		}
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
