package pattern

import (
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

const source = `resource "aws_instance" "web" {
  # A comment.
  count         = var.size
  instance_type = "t3.micro"
  tags          = { env = "prod", name = "web" }
  root_block_device {
    encrypted = false
  }
}
resource "aws_eip" "ip" {
  instance = aws_instance.web[0].id
  name     = join("-", ["a", var.env, "b"])
}
variable "old" { type = string }
locals {
  same  = var.a == var.a ? 1 : 2
  other = var.a == var.b ? 1 : 2
  text  = "x-${var.env}"
}
`

func body(t testing.TB, text string) *hclsyntax.Body {
	f, ds := hclsyntax.ParseConfig([]byte(text), "x.tf", hcl.InitialPos)
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	return f.Body.(*hclsyntax.Body)
}

func TestPatterns(t *testing.T) {
	for pattern, want := range map[string]string{
		`resource "aws_instance" $NAME { $$$ }`:                       `1 NAME="web"`,
		`resource $TYPE $NAME { $$$BODY }`:                            `2 BODY=*,NAME="web",TYPE="aws_instance"`,
		`resource "aws_instance" "$NAME" { $$$ }`:                     `1 NAME=web`,
		`resource "aws_instance" "web" { }`:                           "0",
		`resource $_ $_ { $$$ instance_type = "t3.micro" $$$ }`:       "1",
		`resource $_ $_ { instance_type = $T $$$ }`:                   "0",
		`resource $_ $NAME $BODY`:                                     `2 BODY=*,NAME="web"`,
		`resource "aws_eip" "ip"`:                                     "1",
		`resource $_ $_ { count = $C }`:                               "1 C=var.size",
		"join($ALL)":                                                  `1 ALL="-", ["a", var.env, "b"]`,
		"join()":                                                      "0",
		`resource $_ $_ { $$$ root_block_device { encrypted = $E } }`: "1 E=false",
		"variable $N {\n  type = $T\n}":                               `1 N="old",T=string`,
		"instance_type = $V":                                          `1 V="t3.micro"`,
		"$A = var.size":                                               "1 A=count",
		"count = var.size":                                            "1",
		"count = var.other":                                           "0",
		"$_ = $X == $X ? $$$ : $_":                                    "1 X=var.a",
		"$K = $X == $X ? 1 : 2":                                       "1 K=same,X=var.a",
		"var.$NAME":                                                   "7 NAME=size",
		"aws_instance.$N[$I].id":                                      "1 I=0,N=web",
		"join($SEP, $$$REST)":                                         `1 REST=*,SEP="-"`,
		"[$$$, var.env, $LAST]":                                       `1 LAST="b"`,
		"tags = { env = $E, $$$ }":                                    `1 E="prod"`,
		"{ $$$, name = $N }":                                          `1 N="web"`,
		`text = "x-${$V}"`:                                            "1 V=var.env",
		"$X":                                                          "",
	} {
		p, err := Parse(pattern)
		if err != nil {
			t.Errorf("%s: %v", pattern, err)
			continue
		}
		found := p.Find(body(t, source), source)
		got := string(rune('0' + len(found)))
		if len(found) > 0 {
			var parts []string
			for name, s := range found[0].Single {
				if text := source[s.Start:s.End]; strings.Contains(text, "\n") {
					parts = append(parts, name+"=*")
				} else {
					parts = append(parts, name+"="+text)
				}
			}
			for name := range found[0].Multi {
				parts = append(parts, name+"=*")
			}
			slices.Sort(parts)
			if len(parts) > 0 {
				got += " " + strings.Join(parts, ",")
			}
		}
		if want != "" && got != want {
			t.Errorf("%s: got %q, want %q", pattern, got, want)
		}
	}
}

func TestExact(t *testing.T) {
	p, err := Parse(`join("-")`)
	if err != nil {
		t.Fatal(err)
	}
	if found := p.Find(body(t, source), source); len(found) != 1 || !found[0].Partial {
		t.Error(found)
	}
	p.Exact = true
	if found := p.Find(body(t, source), source); len(found) != 0 {
		t.Error(found)
	}
}

func TestInvalidPatterns(t *testing.T) {
	for _, text := range []string{"", "$$$", "a = 1\nb = 2", "resource {", "a = ", "a = [1", "] x", strings.Repeat("a", maxPattern+1)} {
		if _, err := Parse(text); err == nil {
			t.Errorf("accepted %.20q", text)
		}
	}
}

func TestExpand(t *testing.T) {
	for _, tc := range []struct{ pattern, rewrite, want string }{
		{"count = $C", "for_each = toset([$C])", "for_each = toset([var.size])"},
		{"join($S, $$$R)", "f($$$R)", `f(["a", var.env, "b"])`},
		{"root_block_device { $$$B }", "disk {\n  $$$B\n}", "disk {\n    encrypted = false\n  }"},
		{"count = $C", "x = $OTHER", "x = $OTHER"},
	} {
		p, err := Parse(tc.pattern)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.Find(body(t, source), source)[0].Expand(tc.rewrite, source); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.pattern, got, tc.want)
		}
	}
}

// Each result is the source with every match replaced.
func TestReplace(t *testing.T) {
	for _, tc := range []struct{ source, pattern, rewrite, want string }{
		{"a = f()\nb = f(1, 2)\n", "f($$$A)", "g($$$A)", "a = g()\nb = g(1, 2)\n"},
		{"a = var.x.b.c\n", "var.x.$$$R", "local.x.$$$R", "a = local.x.b.c\n"},
		{"a = x.y[*].id\n", "$X", "($X)", "a = x.y[*].id\n"}, // .id alone is no expression.
		{"a = <<E\nx\nE\n", "a = <<E\nx\nE\n", "a = 1", "a = 1\n"},
		{"a = 1\n", "a = $A", "b = [$A, $$$A]", "b = [1, $$$A]\n"},
	} {
		p, err := Parse(tc.pattern)
		if err != nil {
			t.Errorf("%s: %v", tc.pattern, err)
			continue
		}
		got := tc.source
		for _, m := range slices.Backward(p.Find(body(t, tc.source), tc.source)) {
			got = got[:m.Start] + m.Expand(tc.rewrite, tc.source) + got[m.End:]
		}
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.pattern, got, tc.want)
		}
	}
}

func FuzzPattern(f *testing.F) {
	f.Add(`resource "a" $N { $$$ x = [$$$] }`)
	f.Add("{ $$$, a = $B }")
	f.Fuzz(func(t *testing.T, text string) {
		p, err := Parse(text)
		if err != nil {
			return
		}
		for _, m := range p.Find(body(t, source), source) {
			if m.Start < 0 || m.End > len(source) || m.Start > m.End {
				t.Fatal("match outside the source")
			}
			m.Expand(text, source)
		}
	})
}

// Nodes of a call without a closing parenthesis can end before they start.
func TestUnfinishedCode(t *testing.T) {
	const src = "a = length([\"a\", "
	f, _ := hclsyntax.ParseConfig([]byte(src), "main.tf", hcl.InitialPos)
	for _, text := range []string{"$F($$$A)", "$F($A)", "length($A)", "[$$$A]", "a = $V"} {
		p, err := Parse(text)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range p.Find(f.Body.(*hclsyntax.Body), src) {
			spans := []Span{m.Span}
			for _, s := range m.Single {
				spans = append(spans, s)
			}
			for _, all := range m.Multi {
				spans = append(spans, all...)
			}
			for _, s := range spans {
				if s.Start < 0 || s.End < s.Start || s.End > len(src) {
					t.Errorf("%s finds %v in %d bytes", text, s, len(src))
				}
			}
		}
	}
}
