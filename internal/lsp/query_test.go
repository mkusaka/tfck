package lsp

import (
	"reflect"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/pattern"
)

var queryFixture = map[string]string{
	"main.tf": `resource "cloud_a" "one" {
  tags = { "k" = "v", n = 3 }
  ref  = [var.x, 1]
  none = null
  list = [1, 2]
  net {
    ip {
      v = 4
    }
  }
  dynamic "disk" {
    for_each = []
    content {
      size = 9
    }
  }
}
resource "terraform_data" "t" {}
resource "plain" "p" {}
resource "cloud_a" "two" {
  provider = other.alias
}
ephemeral "cloud_token" "t" {}
action "cloud_run" "r" {}
provider "other" {}
check "c" {
  assert {
    condition     = true
    error_message = "m"
  }
}
moved {
  from = cloud_a.zero
  to   = cloud_a.one
}
`,
	"providers.tf": `terraform {
  required_providers {
    cloud = { source = "app.terraform.io/acme/cloud" }
    other = { version = "1", source = "acme/other" }
  }
}
`,
	"z.tf.json": `{"locals":{"k":"v","a":"b"}}`,
	"vars.tf":   "variable \"x\" {\n  type    = string\n  default = \"d\"\n}\n",
	"main_override.tf": `resource "cloud_a" "one" {
  extra = true
}
`,
	"envs/dev.tfvars": `x = "dev"
`,
	"mod/main.tf": `variable "v" {
  // Slashes.
  #   Hashes.
}
// About the local.
locals {
  # Own.
  w = var.v
}
`,
}

// JSON, override files, nested blocks and positions in variable files.
func TestWorkspaceBlocks(t *testing.T) {
	root, open := openFixture(t, queryFixture)
	for _, tc := range []struct{ kind, text, want string }{
		{"sel", "resource[tags.k=v]", "main.tf:0:0-16:1 cloud_a.one"},
		{"sel", "resource[tags.n=3]", "main.tf:0:0-16:1 cloud_a.one"},
		{"sel", "resource[tags.zz]", "error: nothing matches"},
		{"sel", "resource[none=null]", "main.tf:0:0-16:1 cloud_a.one"},
		{"sel", "resource[list=/1, 2/]", "main.tf:0:0-16:1 cloud_a.one"},
		{"sel", "resource[ref]", "main.tf:0:0-16:1 cloud_a.one"},
		{"sel", "resource[net]", "main.tf:0:0-16:1 cloud_a.one"},
		{"sel", "resource[net.ip.v=4]", "main.tf:0:0-16:1 cloud_a.one"},
		{"sel", "resource[ip]", "error: nothing matches"},
		{"sel", "resource[net.zz]", "error: nothing matches"},
		{"sel", "dynamic[size=9]", "main.tf:10:2-15:3 cloud_a.one.disk"},
		{"sel", "resource[@name=two]", "main.tf:19:0-21:1 cloud_a.two"},
		{"sel", "resource[@address=plain.p]", "main.tf:18:0-18:23 plain.p"},
		{"sel", "*[@module=mod]", "mod/main.tf:0:0-3:1 var.v\nmod/main.tf:7:2-7:11 local.w"},
		{"sel", "resource[@type=plain]", "main.tf:18:0-18:23 plain.p"},
		{"sel", "variable[@type=x]", "error: nothing matches"},
		{"sel", "cloud_a", "main.tf:0:0-16:1 cloud_a.one\nmain.tf:19:0-21:1 cloud_a.two\nmain_override.tf:0:0-2:1 cloud_a.one"},
		{"sel", "other", "main.tf:24:0-24:19 provider.other"},
		{"sel", "net", "main.tf:5:2-9:3 cloud_a.one.net"},
		{"sel", "ip", "main.tf:6:4-8:5 cloud_a.one.net.ip"},
		{"sel", "content", "main.tf:12:4-14:5 cloud_a.one.disk.content"},
		{"sel", "assert", "main.tf:26:2-29:3 check.c.assert"},
		{"sel", "disk", "main.tf:10:2-15:3 cloud_a.one.disk"},
		{"sel", "resource[tags.k.x]", "error: nothing matches"},
		{"sel", "resource[list.x]", "error: nothing matches"},
		{"at", "main.tf:21:1", "main.tf:19:0-21:1 cloud_a.two"},
		{"at", "main.tf:34:5", "main.tf:31:0-34:1 moved"},
	} {
		equalText(t, tc.kind+" "+tc.text, runSelect(t, root, open(), tc.kind, tc.text), tc.want)
	}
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
		"cloud_a.one resource \"one\" . main.tf:1:21-17 @main.tf:34:18",
		"terraform_data.t resource \"t\" . main.tf:18:28-18",
		"plain.p resource \"p\" . main.tf:19:19-19",
		"cloud_a.two resource \"two\" . main.tf:20:21-22 url=\"https://registry.terraform.io/providers/acme/other/latest/docs/resources/a\"",
		"ephemeral.cloud_token.t ephemeral \"t\" . main.tf:23:26-23",
		"action.cloud_run.r action \"r\" . main.tf:24:21-24",
		"provider.other provider \"other\" . main.tf:25:11-25",
		"cloud_a.one resource \"one\" . main_override.tf:1:21-3 @main.tf:34:18",
		"var.x variable \"x\" . vars.tf:1:11-4 type=\"string\" default=\"\\\"d\\\"\" @main.tf:3:15 @envs/dev.tfvars:1:1",
		"local.k local \"k\" . z.tf.json:1:12-1 value=\"v\"",
		"local.a local \"a\" . z.tf.json:1:20-1 value=\"b\"",
		"var.v variable \"v\" mod mod/main.tf:1:11-4 @mod/main.tf:8:11",
		"local.w local \"w\" mod mod/main.tf:8:3-8 value=\"var.v\" docs=\"Own.\"",
	}
	equalText(t, "symbols", strings.Join(got, "\n"), strings.Join(want, "\n"))
}

func TestParsePosition(t *testing.T) {
	for _, tc := range []struct {
		text, file   string
		line, column int
		ok           bool
	}{
		{"f.tf:3", "f.tf", 3, 1, true},
		{"f.tf:3:4", "f.tf", 3, 4, true},
		{"a/b.tftest.hcl:1:2", "a/b.tftest.hcl", 1, 2, true},
		{"x.tf.json:2", "x.tf.json", 2, 1, true},
		{"x.tfvars.json:2", "x.tfvars.json", 2, 1, true},
		{"f.tf:0", "f.tf", 0, 1, false},
		{"f.tf:1:0", "f.tf", 1, 0, false},
		{"f.go:1", "", 0, 0, false},
		{"f.tf", "", 0, 0, false},
	} {
		q, ok := ParsePosition(tc.text)
		if q.File != tc.file || q.Line != tc.line || q.Column != tc.column || ok != tc.ok {
			t.Error(tc.text, q.File, q.Line, q.Column, ok)
		}
	}
}

// The code to remove stands in brackets. "^" marks where its lines were.
func TestRemoval(t *testing.T) {
	for _, tc := range []struct{ source, want string }{
		{"[a]\n", "^"},
		{"x\n\n[a]\n\ny\n", "x\n\n^y\n"},
		{"# license\n\n[a]\n", "# license\n\n^"},
		{"# about\n[a]\n\ny\n", "# about\n^\ny\n"},
		{"x\n\n# about\n// more\n[a]\n\ny\n", "x\n\n^y\n"},
		{"b {\n[a]\n\n  y\n}\n", "b {\n^  y\n}\n"},
		{"x\n[a]\n\ny\n", "x\n^\ny\n"},
		{"  [a] # why\ny\n", "^y\n"},
		{"  [a] // why\ny\n", "^y\n"},
		{"y [a]\n", "y ^\n"},
		{"[a] y\n", "^ y\n"},
		{"x\r\n\r\n[a]\r\n\r\ny\r\n", "x\r\n\r\n^y\r\n"},
		{"x\n\n[a]", "x\n\n^"},
		{"# top\n[a]\n", "# top\n^"},
		{"b {\n  # c\n  [a]\n}\n", "b {\n^}\n"},
	} {
		a, z := strings.IndexByte(tc.source, '['), strings.IndexByte(tc.source, ']')
		text := tc.source[:a] + tc.source[a+1:z] + tc.source[z+1:]
		if start, end := removal(text, a, z-1); text[:start]+"^"+text[end:] != tc.want {
			t.Errorf("%q: %q", tc.source, text[:start]+"^"+text[end:])
		}
	}
}

// byteOffset and place convert between the same positions.
func TestByteOffsets(t *testing.T) {
	const text = "é😀\n\nab\r\n語"
	for i := range text + " " {
		p := place("", "f", text, i)
		if got := byteOffset(text, p.Line, p.Column); got != i {
			t.Error(i, p, got)
		}
	}
	for _, tc := range []struct{ line, column, want int }{{1, 99, 6}, {9, 1, len(text)}, {4, 99, len(text)}, {0, 0, 0}} {
		if got := byteOffset(text, tc.line, tc.column); got != tc.want {
			t.Error(tc, got)
		}
	}
}

func TestApplyEdits(t *testing.T) {
	const text = "0123456789"
	edit := func(start, end int, old, new string) Edit {
		return Edit{Old: old, New: new, path: "f", start: start, end: end}
	}
	if got, err := apply(text, []Edit{edit(0, 2, "01", "a"), edit(2, 2, "", "-"), edit(9, 10, "9", "")}); err != nil || got != "a-2345678" {
		t.Error(got, err)
	}
	for _, edits := range [][]Edit{
		{edit(0, 2, "xx", "a")},
		{edit(9, 11, "9", "a")},
		{edit(0, 3, "012", "a"), edit(2, 4, "23", "b")},
	} {
		if got, err := apply(text, edits); err == nil {
			t.Error("applied", got)
		}
	}
	edits := []Edit{{path: "b", start: 1}, {path: "a", start: 5}, {path: "a", start: 2}}
	sortEdits(edits)
	if edits[0].start != 2 || edits[1].start != 5 || edits[2].path != "b" {
		t.Error(edits)
	}
}

var patternFixture = map[string]string{
	"main.tf": `variable "a" {}
variable "b" {}
locals { x = 1 }

resource "t" "one" {
  size = 1
  name = "n"
}
resource "t" "two" {
  size = 2
}

module "child" {
  source = "./child"
  b      = 2
  a      = 1
}
output "o" { value = [t.two, t.one, t.two] }
`,
	"main_override.tf": `resource "t" "one" {
  size = 3
}
`,
	"child/main.tf": `variable "a" {}
variable "b" {}
`,
	"a.tfvars": `a = 1
b = 2
`,
	"v.tfvars.json": `{"a": 1}`,
	"x.tf.json":     `{"locals":{"j":1}}`,
}

// Override files, values in variable files and JSON that cannot be edited.
func TestPatternChanges(t *testing.T) {
	_, open := openFixture(t, patternFixture)
	for _, tc := range []struct{ kind, text, to, want string }{
		{"rewrite", "resource \"t\" $N { size = $S }", "resource \"u\" $N { size = $S }", "main.tf:9:1 \"resource \\\"t\\\" \\\"two\\\" {\\n  size = 2\\n}\">\"resource \\\"u\\\" \\\"two\\\" { size = 2 }\"\nmain_override.tf:1:1 \"resource \\\"t\\\" \\\"one\\\" {\\n  size = 3\\n}\">\"resource \\\"u\\\" \\\"one\\\" { size = 3 }\"\nskipped main.tf:5:1"},
		{"rewrite", "size = $S", "size = 0", "main.tf:6:3 \"size = 1\">\"size = 0\"\nmain.tf:10:3 \"size = 2\">\"size = 0\"\nmain_override.tf:2:3 \"size = 3\">\"size = 0\""},
		{"rewrite", "$A = 1", "$A = 10", "a.tfvars:1:1 \"a = 1\">\"a = 10\"\nmain.tf:3:10 \"x = 1\">\"x = 10\"\nmain.tf:6:3 \"size = 1\">\"size = 10\"\nmain.tf:16:3 \"a      = 1\">\"a = 10\""},
		{"rename", "variable[@name=a]", "c", "a.tfvars:1:1 \"a\">\"c\"\nchild/main.tf:1:11 \"a\">\"c\"\nmain.tf:1:11 \"a\">\"c\"\nmain.tf:16:3 \"a\">\"c\"\nv.tfvars.json:1:3 \"a\">\"c\""},
		{"rename", "variable", "$NAME", ""},
		{"rename", "resource[@name=one]", "uno", "main.tf:5:15 \"one\">\"uno\"\nmain.tf:18:32 \"one\">\"uno\"\nmain.tf:19:1 \"\">\"\\nmoved {\\n  from = t.one\\n  to   = t.uno\\n}\\n\"\nmain_override.tf:1:15 \"one\">\"uno\""},
		{"delete", "variable[@name=b]", "", "a.tfvars:2:1 \"b = 2\\n\">\"\"\nchild/main.tf:2:1 \"variable \\\"b\\\" {}\\n\">\"\"\nmain.tf:2:1 \"variable \\\"b\\\" {}\\n\">\"\"\nmain.tf:15:1 \"  b      = 2\\n\">\"\""},
		{"delete", "module[@name=child]", "", "main.tf:13:1 \"module \\\"child\\\" {\\n  source = \\\"./child\\\"\\n  b      = 2\\n  a      = 1\\n}\\n\">\"\""},
		{"delete", "variable", "", "error: still in use:\n  v.tfvars.json:1:3 refers to var.a"},
		{"delete", "resource", "", "error: still in use:\n  main.tf:18:25 refers to t.two\n  main.tf:18:32 refers to t.one\n  main.tf:18:39 refers to t.two"},
		{"delete", "local", "", "error: x.tf.json:1:12 is not a block or an argument in HCL syntax"},
		{"delpat", "resource \"t\" $N { size = $S }", "", "error: still in use:\n  main.tf:18:25 refers to t.two\n  main.tf:18:32 refers to t.one\n  main.tf:18:39 refers to t.two"},
		{"delpat", "resource \"t\" $N { }", "", "error: nothing matches"},
		{"delpat", "size = $S", "", "main.tf:6:1 \"  size = 1\\n\">\"\"\nmain.tf:10:1 \"  size = 2\\n\">\"\"\nmain_override.tf:2:1 \"  size = 3\\n\">\"\""},
		{"delpat", "b = $V", "", "a.tfvars:2:1 \"b = 2\\n\">\"\"\nmain.tf:15:1 \"  b      = 2\\n\">\"\""},
		{"delpat", "module \"child\" {}", "", "error: nothing matches"},
	} {
		equalText(t, tc.kind+" "+tc.text+" "+tc.to, changeLines(runChange(t, open(), tc.kind, tc.text, tc.to)), tc.want)
	}
	for _, tc := range []struct{ text, to, want string }{
		{"resource \"t\" $N { $$$ }", "$N_", "error: main.tf:5:1: \"$N_\" is not a valid identifier or is already taken"},
		{"t.$N", "$N_", "error: main.tf:18:23 has no name to change"},
		{"module \"child\" {}", "$N_", "error: nothing matches"},
		{"[$$$, t.two]", "$N_", "error: main.tf:18:22 has no name to change"},
		{"$A = $B", "$N_", "error: a.tfvars:1:1 has no name to change"},
		{"resource \"t\" $N { $$$ }", "x_$N", "main.tf:5:15 \"one\">\"x_one\"\nmain.tf:9:15 \"two\">\"x_two\"\nmain.tf:18:25 \"two\">\"x_two\"\nmain.tf:18:32 \"one\">\"x_one\"\nmain.tf:18:39 \"two\">\"x_two\"\nmain.tf:19:1 \"\">\"\\nmoved {\\n  from = t.one\\n  to   = t.x_one\\n}\\n\"\nmain.tf:19:1 \"\">\"\\nmoved {\\n  from = t.two\\n  to   = t.x_two\\n}\\n\"\nmain_override.tf:1:15 \"one\">\"x_one\""},
	} {
		q, err := pattern.Parse(tc.text)
		if err != nil {
			t.Fatal(err)
		}
		equalText(t, "rename "+tc.text+" "+tc.to, changeLines(open().Rename(Query{Pattern: q}, tc.to)), tc.want)
	}
}

var reachFixture = map[string]string{
	"main.tf": `module "self" {
  source = "./"
}
module "m" {
  source = "./m"
  count  = local.n
  j      = local.tojson
  u      = local.undeclared
  up     = local.provider_arg
}
module "j" {
  source = "./js"
  v      = local.toopaque
}
locals {
  n            = 1
  tojson       = 1
  undeclared   = 1
  provider_arg = 1
  toopaque     = 1
  moved        = 1
  inmodule     = module.m
}
data "d" "moved" {}
moved {
  from = data.d.moved
  to   = local.moved
}
`,
	"m/main.tf": `variable "j" {}
variable "up" {}
output "o" { value = [var.j, var.up] }
`,
	"js/main.tf.json": `{"variable":{"v":{}},"output":{"o":{"value":"${var.\u0076}"}}}`,
	"lib/b/main.tf": `terraform {
  required_providers {}
}
`,
	"lib/s/main.tf": `variable "v" { default = 1 }
output "o" { value = var.v }
`,
	"lib/s/tests/t.tftest.hcl": `run "r" {
  module {
    source = "../lib/s"
  }
}
`,
	"lib/c/main.tf": `variable "p" { default = 1 }
output "o" { value = var.p }
`,
	"main.tftest.hcl": `run "r" {
  module {
    source = "./lib/c"
  }
  variables {
    p = 2
  }
  assert {
    condition     = output.o == 2
    error_message = "m"
  }
}
`,
	"lib/user/main.tf": `module "s" { source = "../s" }
output "x" { value = module.s["k"].o }
output "y" { value = module.s[*].o }
`,
}

func TestUnusedReach(t *testing.T) {
	root, open := openFixture(t, reachFixture)
	got := map[string]map[string]string{}
	for dir, found := range open().Unused() {
		got[relative(root, dir)] = found
	}
	want := map[string]map[string]string{
		".": {
			"data.d.moved":   "data.d.moved is never used",
			"local.inmodule": "local.inmodule is never used",
			"local.moved":    "local.moved is never used",
		},
		"lib/b": {
			"": "Nothing in this repository calls this module, unlike others next to it",
		},
		"lib/c": {
			"": "Nothing in this repository calls this module, unlike others next to it",
		},
		"lib/s": {
			"var.v": "No caller in this repository sets var.v, so it always has its default",
		},
		"lib/user": {
			"": "Nothing in this repository calls this module, unlike others next to it",
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
}
