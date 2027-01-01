package pattern

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// render writes every match as its text, followed by what was bound.
func render(ms []Match, src string) string {
	var out []string
	for _, m := range ms {
		var bound []string
		for name, s := range m.Single {
			bound = append(bound, name+"="+src[s.Start:s.End])
		}
		for name, spans := range m.Multi {
			var texts []string
			for _, s := range spans {
				texts = append(texts, src[s.Start:s.End])
			}
			bound = append(bound, name+"=["+strings.Join(texts, ";")+"]")
		}
		slices.Sort(bound)
		text := src[m.Start:m.End]
		if m.Partial {
			bound = append(bound, "partial")
		}
		out = append(out, strings.TrimSpace(text+" "+strings.Join(bound, " ")))
	}
	return strings.Join(out, " | ")
}

func TestMatches(t *testing.T) {
	for _, tc := range []struct {
		pattern, values string // values are the arguments x0, x1, ... of one block
		exact           bool
		want            string
	}{
		// A traversal pattern finds the start of a longer one.
		{"var.a", "var.a.b\nvar.b.a", false, "var.a"},
		{"var.a", "var.a.b", true, ""},
		{"var.a[0]", "var.a[0].b\nvar.a[1]\nvar.a.b[0]", false, "var.a[0]"},
		{"$$$A.b", "x.y.b", false, "x.y.b A=[x;y]"},
		{"var", "var.a\nf(var.b)", false, ""},
		{"a.*.id", "a.*.id\na[*].id\na.b.id", false, "a.*.id | a[*].id"},
		{"a.b.c", "a.b.c\na.b[c]\na[b].c", false, "a.b.c"},
		// Calls.
		{"g(f(a))", "g(f(a)[0])", false, "g(f(a)[0]) partial"},
		{"g(f(a))", "g(f(a)[0])", true, ""},
		{"f(a)", "f(a)[0]", true, "f(a)"},
		{"f(a)", "f(a, b)\nf(b)\ng(a)", false, "f(a, b) partial"},
		{"f($X)", "f(a, b)", false, "f(a, b) X=a, b"},
		{"f($X)", "f(a, b)", true, ""},
		{"f($X)", "f()", false, ""},
		{"f($$$A)", "f(a)", false, "f(a) A=[a]"},
		{"f()", "f()\nf(a)", false, "f()"},
		{"f($$$A, b)", "f(a, c, b)\nf(b, c)", false, "f(a, c, b) A=[a;c] | f(b, c) A=[] partial"},
		{"f($$$A, $X, $$$B)", "f(a, b, c)", false, "f(a, b, c) A=[] B=[b;c] X=a"},
		{"f($$$_, b)", "f(a, b)", false, "f(a, b)"},
		{"f($_, $_)", "f(a, b)", false, "f(a, b)"},
		{"f($_A, $_A)", "f(a, b)", false, "f(a, b)"},
		{"f($A, $A)", "f(a, b)\nf(c, c)", false, "f(c, c) A=c"},
		{"f($X...)", "f(a...)\nf(a)", false, "f(a...) X=a"},
		{"f(a)", "f(a...)", true, ""},
		// A backtracking attempt keeps what was bound before it.
		{"[$A, $$$, $B]", "[a, b, c]", false, "[a, b, c] A=a B=c"},
		{"[$$$H, x, $$$T]", "[a, x, b, x]", false, "[a, x, b, x] H=[a] T=[b;x]"},
		// Nested matches come outermost first, in source order.
		{"f($X)", "f(f(a))\nf(b)", false, "f(f(a)) X=f(a) | f(a) X=a | f(b) X=b"},
		{"[$$$A]", "[[a], b]", false, "[[a], b] A=[[a];b] | [a] A=[a]"},
		// Each kind of expression differs from its neighbours.
		{"[for v in a : v]", "[for v in a : v]\n[for w in a : w]\n[for v in a : v if v]\n[for k, v in a : v]\n{for v in a : v => v}\n[for v in b : v]\n[v, a, v]", false, "[for v in a : v]"},
		{"[for v in a : $V if $C]", "[for v in a : f(v) if v > 0]\n[for v in a : v]", false, "[for v in a : f(v) if v > 0] C=v > 0 V=f(v)"},
		{"{for k, v in a : k => v}", "{for k, v in a : k => v}\n{for k, v in a : v => k}\n{for k, v in a : k => v...}\n{for k, v in b : k => v}", false, "{for k, v in a : k => v}"},
		{"{for k, v in a : k => v...}", "{for k, v in a : k => v}\n{for k, v in a : k => v...}", false, "{for k, v in a : k => v...}"},
		{"!$X", "!a\n-a\na", false, "!a X=a"},
		{"-x", "-x\n!x\n-y\nx", false, "-x"},
		{"($X)", "(a)\na\n[a]", false, "(a) X=a"},
		{"a + $X", "a + b\na - b\nb + a", false, "a + b X=b"},
		{"$C ? 1 : 2", "a ? 1 : 2\na ? 2 : 1", false, "a ? 1 : 2 C=a"},
		{`"${$X}"`, `"${a}"` + "\na\n" + `"a"` + "\n" + `"${a}-"`, false, `"${a}" X=a`},
		{`"p-${$X}"`, `"p-${a}"` + "\n" + `"q-${a}"`, false, `"p-${a}" X=a`},
		{`""`, `""` + "\n" + `"a"`, false, `""`},
		{`f("$N")`, `f("a")` + "\nf(a)\nf(1)\nf(b.c)", false, `f("a") N=a`},
		{"{ a = $A }", "{ a = 1 }\n{ b = 1 }\n[1]", false, "{ a = 1 } A=1"},
		{"{ $$$A }", "{ a = 1, b = 2 }", false, "{ a = 1, b = 2 } A=[a = 1;b = 2]"},
		{"{ a = 1, $$$ }", "{ a = 1, b = 2 }\n{ b = 2 }", false, "{ a = 1, b = 2 }"},
		{"[a]", "[a, b]\n[a]", false, "[a]"},
		{"[for k, v in a : k if v]", "{for k, v in a : k => v}", false, ""},
		{"{ a = [1], $$$ }", "{ a = [1], b = 2 }", false, "{ a = [1], b = 2 }"},
		{"g([$$$A], $$$B, x)", "g([a], b, x)", false, "g([a], b, x) A=[a] B=[b]"},
		{`f("$N")`, "f(abc)", false, ""},
		{"f($X)", "f(a)\nf(b)\nf(c)\nf(d)\nf(e)\nf(g)\nf(h)\nf(i)", false, "f(a) X=a | f(b) X=b | f(c) X=c | f(d) X=d | f(e) X=e | f(g) X=g | f(h) X=h | f(i) X=i"},
	} {
		var src strings.Builder
		src.WriteString("locals {\n")
		for i, value := range strings.Split(tc.values, "\n") {
			fmt.Fprintf(&src, "x%d = %s\n", i, value)
		}
		src.WriteString("}\n")
		p, err := Parse(tc.pattern)
		if err != nil {
			t.Errorf("%s: %v", tc.pattern, err)
			continue
		}
		p.Exact = tc.exact
		if got := render(p.Find(body(t, src.String()), src.String()), src.String()); got != tc.want {
			t.Errorf("%s (exact %v) in %q:\n got %q\nwant %q", tc.pattern, tc.exact, tc.values, got, tc.want)
		}
	}
}

func TestBodyMatches(t *testing.T) {
	const src = `a "l" {
  x = 1
  b {}
  y = 2
}
`
	whole := strings.TrimSpace(src)
	for _, tc := range []struct {
		pattern string
		exact   bool
		want    string
	}{
		// Arguments and blocks keep their order in the source.
		{`a "l" { $$$A }`, false, whole + " A=[x = 1;b {};y = 2]"},
		{"a $L { x = 1 b {} y = $Y }", true, whole + ` L="l" Y=2`},
		{"a $L { x = 1 }", false, whole + ` L="l" partial`},
		{"a $L { x = 1 }", true, ""},
		{"a $L { $$$ y = 2 }", false, whole + ` L="l"`},
		{"a $L {}", false, ""},
		{"a l {}", false, ""},
		{"b {}", false, "b {}"},
	} {
		p, err := Parse(tc.pattern)
		if err != nil {
			t.Errorf("%s: %v", tc.pattern, err)
			continue
		}
		p.Exact = tc.exact
		if got := render(p.Find(body(t, src), src), src); got != tc.want {
			t.Errorf("%s (exact %v):\n got %q\nwant %q", tc.pattern, tc.exact, got, tc.want)
		}
	}
}

// Matches are in source order, across arguments and nested blocks.
func TestMatchOrder(t *testing.T) {
	const src = "a {\n  b {\n    y = f(a)\n  }\n  z = f(c)\n}\n"
	p, err := Parse("f($X)")
	if err != nil {
		t.Fatal(err)
	}
	if got := render(p.Find(body(t, src), src), src); got != "f(a) X=a | f(c) X=c" {
		t.Error(got)
	}
}

func TestParseForms(t *testing.T) {
	for text, header := range map[string]bool{
		`resource "a" "b"`: true, "resource a b\n": true, `resource "a" "b" {}`: false,
		"locals {}": false, "a.b": false, "x { c = [for v in a : v] }": false, "a = 1": false, "f(a)": false,
		"\n# c\na = 1\n": false, "// c\nx { a = 1 }": false, "x {\n  # c\n}": false,
		"a = {\n}": false, "a = f(b,\n c)": false, "x { a = [1] b = f(c) d = (e) g = {} h = i }": false,
		`x { a = "${b}" c = 1 }`: false,
	} {
		p, err := Parse(text)
		if err != nil {
			t.Errorf("%q: %v", text, err)
		} else if p.Header() != header {
			t.Errorf("%q: header %v", text, p.Header())
		}
	}
	if _, err := Parse("f(" + strings.Repeat(" ", maxPattern-3) + ")"); err != nil {
		t.Error("a pattern of the maximum length:", err)
	}
	const invalid, several = "the pattern is not valid HCL", "a pattern describes one block, argument or expression"
	for text, message := range map[string]string{
		"x { a = }": invalid, "x { 1 }": invalid, "x { a = 1 ": invalid, `x "unclosed`: invalid,
		"x y\nz {}": several, "a = 1 b = 2": several, "a = 1\n$$$": several, "a = 1 }": invalid, "x {} }": invalid,
	} {
		if _, err := Parse(text); err == nil || err.Error() != message {
			t.Errorf("%q: %v", text, err)
		}
	}
}

// Items on one line are split like items on separate lines.
func TestOneLine(t *testing.T) {
	items := []string{"a = b", "c = 1", `d = "s"`, "e = {}", "f = []", "g = h()", "i = [j, k]", "l = m"}
	src := "x {\n" + strings.Join(items, "\n") + "\n}\n"
	p, err := Parse("x { " + strings.Join(items, " ") + " }")
	if err != nil {
		t.Fatal(err)
	}
	p.Exact = true
	if got := p.Find(body(t, src), src); len(got) != 1 {
		t.Error(render(got, src))
	}
}

func TestEncode(t *testing.T) {
	for text, want := range map[string]string{
		"$A $$$B $$$ $_":         "µA µµµB µµµ µ_",
		"$ $$ $a":                "$ $$ $a",
		`"$A"`:                   `"µA"`,
		`"$$$A"`:                 `"µµµA"`,
		`"$A-b" $B`:              `"$A-b" µB`,
		`"a $A" $B`:              `"a $A" µB`,
		`"\"$A" $B`:              `"\"$A" µB`,
		`"\\" $B`:                `"\\" µB`,
		`"\`:                     `"\`,
		`"${$A}$B" $C`:           `"${µA}$B" µC`,
		`"${ {a = $A}["a"] }$B"`: `"${ {a = µA}["a"] }$B"`,
		`"${ "${$A}$B" }$C" $D`:  `"${ "${µA}$B" }$C" µD`,
		`{ } "${ {} }" $A`:       `{ } "${ {} }" µA`,
		`x { y = "}" } $A`:       `x { y = "}" } µA`,
		`"${ {a = 1} == $A }"`:   `"${ {a = 1} == µA }"`,
	} {
		if got := encode(text); got != want {
			t.Errorf("%q: got %q, want %q", text, got, want)
		}
	}
}

func TestExpandCaptures(t *testing.T) {
	const src = "x {\n\ty = f(a, b)\n\tz = g()\n}\n"
	find := func(pattern, src string) Match {
		p, err := Parse(pattern)
		if err != nil {
			t.Fatal(err)
		}
		found := p.Find(body(t, src), src)
		if len(found) != 1 {
			t.Fatal(pattern, render(found, src))
		}
		return found[0]
	}
	two, none := find("f($A, $$$R)", src), find("f($$$R, a, $_)", src)
	for _, tc := range []struct {
		m             Match
		rewrite, want string
	}{
		{two, "$A", "a"},
		{two, "$A$A-$$$R", "aa-b"},
		{two, "$$$B $R", "$$$B $R"},
		{two, "$ $$ $a $B $$$", "$ $$ $a $B $$$"},
		{two, "[\n$A,\n]", "[\n\ta,\n\t]"},
		{none, "h($$$R)", "h()"},
	} {
		if got := tc.m.Expand(tc.rewrite, src); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.rewrite, got, tc.want)
		}
	}
	// A match on the first line has no line break before it.
	if got := find("a = $V", "a = 1\n").Expand("b\n= $V", "a = 1\n"); got != "b\n= 1" {
		t.Errorf("got %q", got)
	}
}

func TestSortMatches(t *testing.T) {
	ms := []Match{{Span: Span{4, 5}}, {Span: Span{0, 2}}, {Span: Span{0, 9}}}
	sortMatches(ms)
	if got := []Span{ms[0].Span, ms[1].Span, ms[2].Span}; !slices.Equal(got, []Span{{0, 9}, {0, 2}, {4, 5}}) {
		t.Error(got)
	}
}

// Every expression, used as a pattern, finds at least itself.
func TestFindsItself(t *testing.T) {
	for _, value := range []string{
		"a", "a.b[0].c", "a[b].c", "a.*.b[0]", "a[*].b.c", "f()[0].a", "f(a, b...)", "a ? b : c", "a + b * c", "!a", "-1", "(a)",
		"[a, [b]]", "{ a = b, (c) = d }", `"a"`, `""`, `"a${b}c"`, `"${a}"`, `"%{ for x in y }${x}%{ endfor }"`,
		"[for a in b : a if a]", "{ for a, b in c : a => b... }", "1.5", "true", "null",
	} {
		src := "x = " + value + "\n"
		p, err := Parse(value)
		if err != nil {
			t.Errorf("%s: %v", value, err)
			continue
		}
		p.Exact = true
		if got := p.Find(body(t, src), src); len(got) == 0 || got[0].Span != (Span{4, 4 + len(value)}) {
			t.Errorf("%s: got %q", value, render(got, src))
		}
	}
}

// The symbol that a splat stands on has no text and is never a match.
func TestNoEmptyMatch(t *testing.T) {
	const src = "x {\n  y = a[*].b\n}\n"
	p, err := Parse("$X")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range p.Find(body(t, src), src) {
		if src[m.Start:m.End] == "[*]" {
			t.Error(render([]Match{m}, src))
		}
	}
}
