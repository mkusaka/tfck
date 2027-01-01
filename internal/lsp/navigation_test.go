package lsp

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
)

var navigationFixture = map[string]string{
	"main.tf": `module "m" {
  source = "./m"
  in     = data.d.x.id
  list   = [count.index, each.key]
}
module "reg" { source = "a/b/c" }
module "pin" {
  source  = "a/b/c//sub"
  version = "1.2.3"
}
module "git" { source = "git::https://example.com/x" }
module "v" { source = "./.terraform/modules/v" }
module "none" { source = "./none" }
module "empty" { source = "./envs" }
data "d" "x" {}
provider "p" {}
resource "t" "c" {
  count = 2
  a     = count.index
  b     = file("${path.module}/m")
  c     = file("${path.module}/missing")
  d     = file("${path.module}/f.txt")
}
resource "t" "e" {
  for_each = {}
  a        = each.value
}
output "o" { value = module.m.zz }
resource "t" "last" {}
output "p" { value = module.m. }`,
	"f.txt": ``,
	"m/b.tf": `output "zb" { value = 1 }
output "za" {
  description = " The A. "
  value       = 2
}
output "other" { value = 3 }
variable "in" {}
`,
	".terraform/modules/v/main.tf": `variable "v" {}
`,
	"node_modules/x/main.tf": `locals { nodemod = 1 }
`,
	".hidden/main.tf": `locals { hidden = 1 }
`,
	"envs/a/b/deep.tfvars": `toodeep = 1
`,
	"envs/a/two.tfvars": `two = 1
`,
	"envs/.secret.tfvars": `secret = 1
`,
	"envs/one.tfvars": `one = 1
`,
	"node_modules/n.tfvars": `nm = 1
`,
	"sub/main.tf": `locals { sub = 1 }
`,
	"sub/s.tfvars": `insub = 1
`,
}

// What the editor gets for a cursor at "|" in main.tf.
func TestNavigationRequests(t *testing.T) {
	root, p := workspaceFixture(t, navigationFixture)
	rel := func(uri any) string { return relative(root, localURIPath(uri.(string))) }
	// Variable files belong to the module down to two directories below it.
	if names := p.module(root).names; !slices.Equal(names, []string{"main.tf", "envs/one.tfvars", "envs/a/two.tfvars"}) {
		t.Error("files", names)
	}
	var dirs []string
	for _, d := range p.directories() {
		dirs = append(dirs, relative(root, d))
	}
	if !slices.Equal(dirs, []string{".", "m", "sub"}) {
		t.Error("directories", dirs)
	}
	var show func(v any) string
	show = func(v any) string {
		switch x := v.(type) {
		case []object:
			var out []string
			for _, o := range x {
				out = append(out, show(o))
			}
			return strings.Join(out, "; ")
		case object:
			if c, ok := x["changes"].(map[string][]object); ok {
				var out []string
				for uri, edits := range c {
					out = append(out, rel(uri)+": "+show(edits))
				}
				sort.Strings(out)
				return strings.Join(out, " | ")
			}
			var out []string
			if u, ok := x["uri"]; ok {
				out = append(out, rel(u))
			}
			if u, ok := x["target"].(string); ok {
				if strings.HasPrefix(u, "file:") {
					u = rel(u)
				}
				out = append(out, "->"+u)
			}
			for _, k := range []string{"label", "name"} {
				if s, ok := x[k]; ok {
					out = append(out, fmt.Sprint(s))
				}
			}
			if r, ok := x["range"].(span); ok {
				out = append(out, fmt.Sprintf("%d:%d-%d:%d", r.Start.Line, r.Start.Character, r.End.Line, r.End.Character))
			}
			if s, ok := x["newText"]; ok {
				out = append(out, fmt.Sprintf("%q", s))
			}
			if s, ok := x["contents"]; ok {
				out = append(out, fmt.Sprintf("%q", s.(object)["value"]))
			}
			return strings.Join(out, " ")
		case span:
			return show(object{"range": x})
		}
		return fmt.Sprint(v)
	}
	lines := strings.SplitAfter(navigationFixture["main.tf"], "\n")
	at := func(marker string) params {
		t.Helper()
		before, after, _ := strings.Cut(marker, "|")
		for i, line := range lines {
			if k := strings.Index(line, before+after); k >= 0 {
				return params{Position: position{i, k + len(before)}}
			}
		}
		t.Fatal("no", marker)
		return params{}
	}
	for _, tc := range []struct {
		method, at, name string // "decl" asks references for the declaration.
		code             int
		want             string
	}{
		{"definition", "source = \"./|m", "", 0, "m/b.tf 0:0-0:0"},
		{"definition", "in|     = data", "", 0, "m/b.tf 6:10-6:12"},
		{"definition", "= |data.d.x.id", "", 0, "main.tf 14:10-14:11"},
		{"definition", "data.d.x|.id", "", 0, "main.tf 14:10-14:11"},
		{"definition", "count.in|dex, each", "", 0, "<nil>"},
		{"definition", "= count.in|dex\n", "", 0, "main.tf 17:2-17:11"},
		{"definition", "= each.va|lue", "", 0, "main.tf 24:2-24:15"},
		{"definition", "each.k|ey", "", 0, "<nil>"},
		{"definition", "module.m.z|z", "", 0, "<nil>"},
		{"definition", "source = \"./.terraform/modules/|v", "", 0, ".terraform/modules/v/main.tf 0:0-0:0"},
		{"definition", "source = \"./n|one", "", 0, ""},
		{"definition", "source = \"./en|vs", "", 0, ""},
		{"definition", "\"a/b/|c\" }", "", 0, "<nil>"},
		{"definition", "resource \"t\" \"c|\"", "", 0, "main.tf 16:14-16:15"},
		{"references", "data \"d\" \"x|", "", 0, "main.tf 2:18-2:19"},
		{"references", "data \"d\" \"x|", "decl", 0, "main.tf 2:18-2:19; main.tf 14:10-14:11"},
		{"references", "in|     = data", "", 0, "main.tf 2:2-2:4"},
		{"documentHighlight", "in|     = data", "", 0, "2:2-2:4"},
		{"documentHighlight", "data \"d\" \"x|", "", 0, "2:18-2:19; 14:10-14:11"},
		{"hover", "data.d.x|.id", "", 0, "<nil>"},
		{"hover", "in|     = data", "", 0, "2:2-2:4 \"var.in : dynamic\\nnullable, required input\""},
		{"hover", "source = \"./|m", "", 0, "<nil>"},
		{"prepareRename", "data \"d\" \"x|", "y", 0, "14:10-14:11"},
		{"prepareRename", "provider \"p|", "y", 0, "<nil>"},
		{"prepareRename", "source = \"./|m", "y", 0, "<nil>"},
		{"prepareRename", "module.m.z|z", "y", 0, "<nil>"},
		{"prepareRename", "module \"v", "y", 0, "11:8-11:9"},
		{"rename", "data \"d\" \"x|", "y", 0, "main.tf: 2:18-2:19 \"y\"; 14:10-14:11 \"y\""},
		{"rename", "data \"d\" \"x|", "x", 0, "main.tf: 2:18-2:19 \"x\"; 14:10-14:11 \"x\""},
		{"rename", "data \"d\" \"x|", "1y", -32602, "<nil>"},
		{"rename", "resource \"t\" \"last|", "end", 0, "main.tf: 28:14-28:18 \"end\"; 29:32-29:32 \"\\n\\nmoved {\\n  from = t.last\\n  to   = t.end\\n}\\n\""},
		{"rename", "resource \"t\" \"last|", "c", -32602, "<nil>"},
		{"rename", "resource \"t\" \"last|", "last", 0, "main.tf: 28:14-28:18 \"last\""},
		{"rename", "in|     = data", "inn", 0, "m/b.tf: 6:10-6:12 \"inn\" | main.tf: 2:2-2:4 \"inn\""},
		{"rename", "provider \"p|", "y", 0, "<nil>"},
	} {
		q := at(tc.at)
		q.NewName = tc.name
		q.Context.IncludeDeclaration = tc.name == "decl"
		var got any
		code := 0
		if tc.method == "hover" {
			got = p.hover(root, "main.tf", q)
		} else {
			got, code = p.navigate("textDocument/"+tc.method, root, "main.tf", q)
		}
		if code != tc.code || show(got) != tc.want {
			t.Errorf("%s %q %q: %d %q", tc.method, tc.at, tc.name, code, show(got))
		}
	}
	for _, tc := range []struct{ at, want string }{
		{"module.m.z|z", "za; zb"},
		{"module.m.|zz", "other; za; zb"},
		{"module.m. |}", ""},
		{"in     = data|", ""},
		{"module.m.z|", "za; zb"},
	} {
		equalText(t, tc.at, show(p.completeOutput(root, "main.tf", at(tc.at))), tc.want)
	}
	equalText(t, "links", show(p.links(root, "main.tf")), "->m/b.tf 1:12-1:15; ->https://registry.terraform.io/modules/a/b/c/latest 5:25-5:30; ->https://registry.terraform.io/modules/a/b/c/1.2.3 7:13-7:23; ->.terraform/modules/v/main.tf 11:23-11:45; ->f.txt 21:31-21:36")
	for _, tc := range []struct{ query, want string }{
		{"", "module.m; module.reg; module.pin; module.git; module.v; module.none; module.empty; data.d.x; provider.p; t.c; t.e; output.o; t.last; output.p; output.zb; output.za; output.other; var.in; local.sub"},
		{"D.X", "data.d.x"},
		{"zb", "output.zb"},
		{"nodemod", ""},
		{"hidden", ""},
	} {
		equalText(t, "search "+tc.query, show(p.search(tc.query)), tc.want)
	}
}
