package lsp

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// The cursor is at "|". asked names the block whose arguments are looked up.
// Items are label:kind:order:detail:documentation.
func TestComplete(t *testing.T) {
	arguments := []Argument{
		{Name: "name", Type: "string", Required: true, Values: []string{"alpha", "beta"}, Limit: "<= 5", Default: "alpha", Replaces: true},
		{Name: "net", Block: true},
		{Name: "nat", Block: true, Required: true},
		{Name: "on", Type: "bool"},
		{Name: "bare"},
	}
	const (
		every = "name:10:0name:required string:values: alpha, beta\nlimit: <= 5\ndefault: alpha\nA change replaces the object.;net:7:1net:block:<nil>;nat:7:0nat:required block:<nil>;on:10:1on:bool:<nil>;bare:10:1bare:<nil>:<nil>"
		na    = "name:10:0name:required string:values: alpha, beta\nlimit: <= 5\ndefault: alpha\nA change replaces the object.;nat:7:0nat:required block:<nil>"
		top   = "terraform:14:<nil>:<nil>:<nil>;locals:14:<nil>:<nil>:<nil>;variable:14:<nil>:<nil>:<nil>;module:14:<nil>:<nil>:<nil>;output:14:<nil>:<nil>:<nil>;resource:14:<nil>:<nil>:<nil>;data:14:<nil>:<nil>:<nil>;ephemeral:14:<nil>:<nil>:<nil>;action:14:<nil>:<nil>:<nil>;provider:14:<nil>:<nil>:<nil>;check:14:<nil>:<nil>:<nil>;import:14:<nil>:<nil>:<nil>;removed:14:<nil>:<nil>:<nil>;moved:14:<nil>:<nil>:<nil>"
	)
	for _, tc := range []struct {
		source, asked, items string
		none, whole          bool
	}{
		{"res|", "", "resource:14:<nil>:<nil>:<nil>", false, true},
		{"|", "", top, false, true},
		{"  mo|", "", "module:14:<nil>:<nil>:<nil>;moved:14:<nil>:<nil>:<nil>", false, true},
		{"x|", "", "", false, true},
		{"res| x", "", "", true, false},
		{"locals {\n  a = 1\n}\n|", "", top, false, true},
		{"locals {\n  |\n}", "locals  []", every, false, true},
		{"resource \"aws_|", "resource  []", "", false, true},
		{"data \"aws_i|", "data  []", "", false, true},
		{"ephemeral \"|", "ephemeral  []", "name:7:<nil>:<nil>:<nil>;net:7:<nil>:<nil>:<nil>;nat:7:<nil>:<nil>:<nil>;on:7:<nil>:<nil>:<nil>;bare:7:<nil>:<nil>:<nil>", false, true},
		{"module \"aws|", "", "", true, false},
		{"resource \"t\" \"n\" {\n  |\n}", "resource t.n []", every, false, true},
		{"resource \"t\" \"n\" {\n  na|\n}", "resource t.n []", na, false, true},
		{"resource \"t\" \"n\" {\n  na| = 1\n}", "", "", true, false},
		{"resource \"t\" \"n\" {\n  na|me\n}", "resource t.n []", na, false, true},
		{"resource \"t\" \"n\" {\n  name = \"a\"\n  |\n}", "resource t.n []", "net:7:1net:block:<nil>;nat:7:0nat:required block:<nil>;on:10:1on:bool:<nil>;bare:10:1bare:<nil>:<nil>", false, true},
		{"resource \"t\" \"n\" {\n  tags = {\n    |\n  }\n}", "", "", true, false},
		{"resource \"t\" \"n\" {\n  net {\n    |\n  }\n}", "resource t.n [\"net\"]", every, false, true},
		{"resource \"t\" \"n\" {\n  dynamic \"net\" {\n    content {\n      |\n    }\n  }\n}", "resource t.n [\"net\"]", every, false, true},
		{"resource \"t\" \"n\" {\n  dynamic \"net\" {\n    |\n  }\n}", "resource t.n [\"net\" \"\"]", every, false, true},
		{"resource \"t\" \"n\" {\n  net {\n    content {\n      |\n    }\n  }\n}", "resource t.n [\"net\" \"content\"]", every, false, true},
		{"resource \"t\" \"n\" { |", "", "", true, false},
		{"resource \"t\" \"n\" {\n  a.b|\n}", "", "", true, false},
		{"resource \"t\" \"n\" {\n  foo |\n}", "", "", true, false},
		{"resource \"t\" \"n\" {\n  name = |\n}", "resource t.n []", "\"alpha\":12:0\"alpha\":<nil>:<nil>;\"beta\":12:0\"beta\":<nil>:<nil>", false, false},
		{"resource \"t\" \"n\" {\n  name = \"|\"\n}", "resource t.n []", "alpha:12:0alpha:<nil>:<nil>;beta:12:0beta:<nil>:<nil>", false, true},
		{"resource \"t\" \"n\" {\n  name = \"al|\n}", "resource t.n []", "alpha:12:0alpha:<nil>:<nil>", false, true},
		{"resource \"t\" \"n\" {\n  name = be|\n}", "resource t.n []", "", false, false},
		{"resource \"t\" \"n\" {\n  on = |\n}", "resource t.n []", "true:12:0true:<nil>:<nil>;false:12:0false:<nil>:<nil>", false, false},
		{"resource \"t\" \"n\" {\n  on = f|\n}", "resource t.n []", "false:12:0false:<nil>:<nil>", false, false},
		{"resource \"t\" \"n\" {\n  on = \"|\"\n}", "resource t.n []", "", false, true},
		{"resource \"t\" \"n\" {\n  other = |\n}", "resource t.n []", "", false, false},
		{"name = |", "", "", true, false},
	} {
		before, after, _ := strings.Cut(tc.source, "|")
		asked := ""
		items, whole := complete(newDocument(before+after), len(before), func(_, kind string, labels, path []string) []Argument {
			asked = fmt.Sprintf("%s %s %q", kind, strings.Join(labels, "."), path)
			return arguments
		})
		var got []string
		for _, x := range items {
			got = append(got, fmt.Sprint(x["label"], ":", x["kind"], ":", x["sortText"], ":", x["detail"], ":", x["documentation"]))
		}
		if asked != tc.asked || (items == nil) != tc.none || strings.Join(got, ";") != tc.items || whole != tc.whole {
			t.Errorf("%q: asked %q, items %q, none %v, whole %v", tc.source, asked, got, items == nil, whole)
		}
	}
	if items, whole := complete(newDocument("a {\n  \n}"), 6, func(string, string, []string, []string) []Argument { return nil }); items != nil || whole {
		t.Error("unknown block", items, whole)
	}
}

// Unfinished text is closed, so that the rest of a file still parses.
func TestUnfinished(t *testing.T) {
	for _, tc := range []struct{ text, before, tail string }{
		{"", "", ""},
		{"x", "x", ""},
		{"locals { a = ", "locals {\n a = ", "\n}\n"},
		{"resource \"a\" \"b\" {", "resource \"a\" \"b\" {\n", "\n}\n"},
		{"x = {", "x = {", "\n}\n"},
		{"x = [", "x = [", "\n]"},
		{"x = max(", "x = max(", "\n)"},
		{"x = [{", "x = [{", "\n}\n]"},
		{"a ? {", "a ? {", "\n}\n"},
		{"x = \"", "x = \"", "\"\n"},
		{"x = \"${var.", "x = \"${var.", "\n}\n\""},
		{"x = \"a\\\"{", "x = \"a\\\"{", "\"\n"},
		{"x = \"${a}{[", "x = \"${a}{[", "\"\n"},
		{"f({a=1})", "f({a=1})", ""},
		{"x = [1]}", "x = [1]}", ""},
		{"x = \"${ {a = \"", "x = \"${ {\na = \"", "\"\n}\n}\n\""},
		{"x = \"\\", "x = \"\\", "\"\n"},
		{")", ")", ""},
		{"a = (\n{", "a = (\n{\n", "\n}\n)"},
		{"x =\t{", "x =\t{", "\n}\n"},
		{"x = { a = {", "x = { a = {", "\n}\n}\n"},
	} {
		if before, tail := unfinished(tc.text); before != tc.before || tail != tc.tail {
			t.Errorf("%q: %q %q", tc.text, before, tail)
		}
	}
	for _, text := range []string{"locals { a = [{ b = max(", "locals { a = \"${max([", "resource \"a\" \"b\" {\n  c {"} {
		before, tail := unfinished(text)
		_, ds := hclsyntax.ParseConfig([]byte(before+"1"+tail+"locals { z = 1 }\n"), "x.tf", hcl.InitialPos)
		for _, d := range ds {
			if d.Subject.Start.Line > strings.Count(before+tail, "\n") {
				t.Errorf("%q breaks the rest: %s", text, d)
			}
		}
	}
}
