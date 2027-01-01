package lsp

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

var indexFixture = map[string]string{
	"a.tf": `resource "t" "c" {
  count = 2
  provider = aws.east
}
resource "t" "fe" {
  count = 1
  for_each = {}
  provider = aws
}
module "m" {
  source = "./m"
  version = "1.0.0"
  providers = { aws = aws.west, aws.x = aws }
  depends_on = [t.c]
  arg = module.other["k"].out
  s = module.other[*].splatted
  n = module.other.plain
  i = module.other[0]
}
moved {
  from = t.a
  to   = t.b
}
removed {
  from = t.gone
}
locals {
  p = file("${path.module}/a.txt")
  q = core::templatefile("${path.module}/b.tpl", {})
  no1 = upper("${path.module}/c")
  no2 = file("${path.root}/d")
  no3 = file("${path.module}e")
  no4 = file("${var.x}/f")
  no5 = file("g")
  no6 = file("${path.module}/h${var.x}")
  no7 = file()
  no8 = resource.t.c.id
  no9 = data.d.n.x + ephemeral.e.n.y + action.a.n + each.key + count.index + self.a + path.cwd + terraform.workspace
}
resource "bad type" "x" {}
resource "t" "bad name" {}
provider "aws" {}
provider "aws" {
  alias = "east"
}
provider "gcp" {
  alias = var.a
}
check "k" {}
variable "v" {}
`,
	"j.tf.json":       `{"moved":{"from":"t.a","to":"t.b"},"output":{"o":{"value":"${var.x}"}},"locals":{"e\u0073c":1,"u":"${var.a\u0062}","lit":"\u0041"}}`,
	"bad.tfvars.json": `[1`,
	"t.tftest.hcl": `variables {
  top = 1
}
run "one" {
  variables {
    in = 2
  }
  assert {
    condition     = output.o == var.in
    error_message = "x"
  }
}
run "two words" {
  module {
    source  = "./setup"
    version = "2"
    other   = 1
  }
  variables {
    given  = var.top
    source = "ignored"
  }
  assert {
    condition = output.made
  }
}
`,
	"README.md":        `locals { x = 1 }`,
	"main_override.tf": `locals { o = 1 }`,
}

// Everything that a file declares and refers to. The text after a name is what
// stands in the source, so an edit of that span changes the name.
func TestIndex(t *testing.T) {
	want := map[string][]string{
		"README.md": {
			`input=false override=false`,
		},
		"a.tf": {
			`input=false override=false`,
			`sym t.c c 0 true`,
			`sym provider.aws.east east 2 false`,
			`sym t.fe fe 4 true`,
			`sym provider.aws aws 7 false`,
			`sym module.m m 9 true`,
			`sym provider.aws.west west 12 false`,
			`sym provider.aws aws 12 false`,
			`sym t.c c 13 false`,
			`sym module.other other 14 false`,
			`sym module.other other 15 false`,
			`sym module.other other 16 false`,
			`sym module.other other 17 false`,
			`sym t.a a 20 false`,
			`sym t.b b 21 false`,
			`sym t.gone gone 24 false`,
			`sym local.p p 27 true`,
			`sym local.q q 28 true`,
			`sym local.no1 no1 29 true`,
			`sym local.no2 no2 30 true`,
			`sym local.no3 no3 31 true`,
			`sym local.no4 no4 32 true`,
			`sym var.x x 32 false`,
			`sym local.no5 no5 33 true`,
			`sym local.no6 no6 34 true`,
			`sym var.x x 34 false`,
			`sym local.no7 no7 35 true`,
			`sym local.no8 no8 36 true`,
			`sym t.c c 36 false`,
			`sym local.no9 no9 37 true`,
			`sym data.d.n n 37 false`,
			`sym ephemeral.e.n n 37 false`,
			`sym action.a.n n 37 false`,
			`sym provider.aws aws 41 true`,
			`sym provider.aws.east east 43 true`,
			`sym var.a a 46 false`,
			`sym var.v v 49 true`,
			`call m ./m 1.0.0 ./m [arg i n s]`,
			`out other out`,
			`out other plain`,
			`out other splatted`,
			`path a.txt a.txt`,
			`path b.tpl b.tpl`,
			`state "{\n  from = t.a\n  to   = t.b\n}"`,
			`state "{\n  from = t.gone\n}"`,
			`count t.c "{\n  count = 2\n  provider = aws.east\n}"`,
			`each t.fe "{\n  count = 1\n  for_each = {}\n  provider = aws\n}"`,
		},
		"bad.tfvars.json": {
			`input=true override=false`,
		},
		"j.tf.json": {
			`input=false override=false`,
			`sym t.a a 0 false`,
			`sym t.b b 0 false`,
			`sym output.o o 0 true`,
			`sym var.x x 0 false`,
			`sym local.u u 0 true`,
			`sym local.lit lit 0 true`,
			`state "\"from\":\"t.a\""`,
			`state "\"to\":\"t.b\""`,
		},
		"main_override.tf": {
			`input=false override=true`,
			`sym local.o o 0 true`,
		},
		"t.tftest.hcl": {
			`input=false override=false`,
			`sym var.top top 1 false`,
			`sym var.in in 5 false`,
			`sym output.o o 8 false`,
			`sym var.in in 8 false`,
			`call run two words ./setup 2 ./setup [given]`,
			`out run two words made`,
		},
	}
	for name, src := range indexFixture {
		idx := parse(name, newDocument(src))
		got := []string{fmt.Sprintf("input=%v override=%v", idx.input, idx.override)}
		add := func(format string, args ...any) {
			got = append(got, strings.TrimSuffix(fmt.Sprintln(fmt.Sprintf(format, args...)), "\n"))
		}
		for _, s := range idx.symbols {
			add("sym %s %s %d %v", s.name, src[s.start:s.end], idx.pos(s.start).Line, s.decl)
		}
		for _, c := range idx.calls {
			var arguments []string
			for _, a := range c.arguments {
				arguments = append(arguments, a.name)
			}
			slices.Sort(arguments)
			add("call %s %s %s %s %v", c.name, c.source, c.version, src[c.at.start:c.at.end], arguments)
		}
		unordered := len(got)
		for _, o := range idx.outputs {
			add("out %s %s", o.call, o.name)
		}
		for _, p := range idx.paths {
			add("path %s %s", p.path, src[p.at.start:p.at.end])
		}
		for _, r := range idx.state {
			add("state %q", src[r.start:r.end])
		}
		slices.Sort(got[unordered:]) // These follow the order of a map.
		for _, s := range idx.counts {
			add("count %s %q", s.address, src[s.start:s.end])
		}
		for _, s := range idx.scopes {
			add("each %s %q", s.address, src[s.start:s.end])
		}
		equalText(t, name, strings.Join(got, "\n"), strings.Join(want[name], "\n"))
	}
}
