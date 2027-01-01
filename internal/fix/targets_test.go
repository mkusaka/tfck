package fix

import (
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/analysis"
)

// marked removes the angle brackets from text and returns the spans they enclosed.
func marked(text string) (string, []Span) {
	var out strings.Builder
	var spans []Span
	var open []int
	for _, c := range text {
		switch c {
		case '⟨':
			open = append(open, len(spans))
			spans = append(spans, Span{out.Len(), 0})
		case '⟩':
			spans[open[len(open)-1]].End = out.Len()
			open = open[:len(open)-1]
		default:
			out.WriteRune(c)
		}
	}
	return out.String(), spans
}

// patched applies the changes and checks that the result still parses.
func patched(t *testing.T, src string, changes []change) string {
	t.Helper()
	sortChanges(changes)
	got := apply([]byte(src), changes)
	if _, ds := hclsyntax.ParseConfig(got, "main.tf", hcl.InitialPos); ds.HasErrors() {
		t.Errorf("edit of %q does not parse: %q: %s", src, got, ds)
	}
	return string(got)
}

func TestNameEdits(t *testing.T) {
	const (
		expr   = "TFCK_EXPRESSION"
		ref    = "TFCK_REFERENCE"
		hidden = "TFCK_HIDDEN_ATTRIBUTE"
		extra  = "TFCK_EXTRA"
	)
	for _, c := range []struct {
		src, code, suggestion, want string // an empty want means no edit
	}{
		{"⟨nmae⟩ = 1", expr, "name", "name = 1"},
		{"⟨nmae⟩ = 1", expr, "na me", ""},
		{"⟨name⟩ = 1", expr, "name", ""},
		{"⟨lifecyle⟩ {}", "TFCK_BLOCK", "lifecycle", "lifecycle {}"},
		{"⟨lifecyle⟩ {}", expr, "lifecycle", ""},

		{"x = { ⟨fro⟩ = 1 }", expr, "for", ""},
		{"x = { ⟨fro⟩ = 1 }", expr, "from", "x = { from = 1 }"},
		{"x = { ⟨\"fro\"⟩ = 1 }", expr, "for", "x = { \"for\" = 1 }"},
		{"x = { \"⟨fro⟩\" = 1 }", expr, "for", "x = { \"for\" = 1 }"},
		{"x = { ⟨(nmae)⟩ = 1 }", expr, "name", ""},
		{"x = { (⟨nmae⟩) = 1 }", expr, "name", "x = { (name) = 1 }"}, // a traversal, not a key
		{"x = { ⟨nmae⟩ = 1, other = 2 }", extra, "name", "x = { name = 1, other = 2 }"},
		{"x = { ⟨nmae⟩ = 1, name = 2 }", extra, "name", ""},
		{"x = { ⟨nmae⟩ = 1, \"name\" = 2 }", "TFCK_ARGUMENT", "name", ""},
		{"x = { ⟨nmae⟩ = 1, (var.k) = 2 }", extra, "name", ""},
		{"x = { ⟨nmae⟩ = 1, name = 2 }", expr, "name", "x = { name = 1, name = 2 }"},

		{"x = ⟨tru⟩.a", expr, "true", ""},
		{"x = ⟨fals⟩.a", expr, "false", ""},
		{"x = ⟨nul⟩.a", expr, "null", ""},
		{"x = ⟨va⟩.a", expr, "var", "x = var.a"},
		{"x = a.⟨tru⟩", expr, "true", "x = a.true"},
		{"x = a.⟨fro⟩", expr, "for", "x = a.for"},
		{"x = a⟨.nmae⟩.b", expr, "name", "x = a.name.b"},
		{"x = ⟨var.nmae.nmae⟩", expr, "name", "x = var.nmae.name"},
		{"x = ⟨local.nmae.id⟩", ref, "name", "x = local.name.id"},
		{"x = ⟨data.t.nmae.id⟩", ref, "name", "x = data.t.name.id"},
		{"x = ⟨ephemeral.t.nmae.id⟩", ref, "name", "x = ephemeral.t.name.id"},
		{"x = ⟨action.t.nmae.id⟩", ref, "name", "x = action.t.name.id"},
		{"x = ⟨local.nmae.id⟩", ref, "local.name", "x = local.name.id"},
		{"x = ⟨data.t.nmae.id⟩", ref, "data.t.name", "x = data.t.name.id"},
		{"x = ⟨locl.name⟩", ref, "local.name", "x = local.name"},
		{"x = ⟨locl.name⟩", ref, "true.name", ""},
		{"x = ⟨locl.nmae⟩", ref, "local.name", ""},
		{"x = ⟨local.nmae⟩", ref, "local.na me", ""},
		{"x = ⟨local.nmae⟩", ref, "local.name.id", ""},
		{"x = ⟨data.nmae⟩", ref, "data.t.name", ""},
		{"x = ⟨data.t[0].nmae⟩", ref, "data.t.name", ""},
		{"x = ⟨local.name⟩", ref, "local.name", ""},
		{"x = ⟨local.nmae⟩", expr, "local.name", ""},
		{"x = ⟨f().a.nmae⟩", expr, "name", "x = f().a.name"},
		{"x = ⟨f().nmae⟩", ref, "name", ""},
		{"x = ⟨f().nmae⟩", ref, "a.name", ""},

		{"x = a⟨[\"nmae\"]⟩", hidden, "name", "x = a[\"name\"]"},
		{"x = a⟨[ \"nmae\" ]⟩", hidden, "name", "x = a[ \"name\" ]"},
		{"x = a⟨[\"nmae\"]⟩", expr, "name", ""},
		{"x = a⟨[\"a b\"]⟩", hidden, "name", ""},
		{"x = a⟨[\"\"]⟩", hidden, "name", ""},
		{"x = a⟨[\"nm\\u0061e\"]⟩", hidden, "name", ""},
		{"x = a⟨[0]⟩", hidden, "name", ""},

		{"x = lookup(m, ⟨\"nmae\"⟩, 1)", hidden, "name", "x = lookup(m, \"name\", 1)"},
		{"x = core::lookup(m, ⟨(\"nmae\")⟩, 1)", hidden, "name", "x = core::lookup(m, (\"name\"), 1)"},
		{"x = lookup(m, ⟨\"nmae\"⟩, 1)", expr, "name", ""},
		{"x = lookup(m, ⟨\"n${a}\"⟩, 1)", hidden, "name", ""},
		{"x = lookup(m, ⟨\"nmae\"⟩)", hidden, "name", ""},
		{"x = lookup(m, ⟨\"nmae\"⟩, a...)", hidden, "name", ""},
		{"x = element(m, ⟨\"nmae\"⟩, 1)", hidden, "name", ""},
	} {
		src, spans := marked(c.src)
		got := parse("main.tf", src).names(t.Context(), []NameRequest{{spans[0], c.code, c.suggestion}})[0]
		if got.Start >= got.End {
			if c.want != "" {
				t.Errorf("%s %s %q: no edit", c.code, c.src, c.suggestion)
			}
		} else if out := patched(t, src, []change{got}); out != c.want {
			t.Errorf("%s %s %q: got %q, want %q", c.code, c.src, c.suggestion, out, c.want)
		}
	}

	src, spans := marked("⟨nmae⟩ = 1")
	req := func(suggestion string) NameRequest { return NameRequest{spans[0], expr, suggestion} }
	if got := NameTargets(t.Context(), "main.tf", src, []NameRequest{req("name"), req("name")}); got[0] != spans[0] || got[1] != spans[0] {
		t.Error("requests that agree:", got)
	}
	if NameTargets(t.Context(), "main.tf", src+" {", []NameRequest{req("name")})[0] != (Span{}) {
		t.Error("edited a file that does not parse")
	}
	// A request keeps no edit once another asks for a different name in its place.
	if got := parse("main.tf", "x = local.nmae").names(t.Context(), []NameRequest{{Span{4, 14}, ref, "local.name"}, {Span{4, 14}, ref, "local.nme"}}); got[0].text != "name" || got[1].text != "nme" {
		t.Error("requests are independent:", got)
	}
}

func TestUnsafeEdits(t *testing.T) {
	const (
		compare = "TFCK_COMPARE"
		try     = "TFCK_TRY"
		lookup  = "TFCK_LOOKUP"
		convert = "TFCK_CONVERSION"
		branch  = "TFCK_NULL_BRANCH"
		dup     = "TFCK_DUPLICATE_KEY"
		coerce  = "TFCK_COERCE"
	)
	for _, c := range []struct {
		src, code, want string // src has the value of x; an empty want means no edit
		types           string // "actual expected" of a coercion
	}{
		{"⟨var.a == []⟩", compare, "length(var.a) == 0", ""},
		{"⟨[] != var.a⟩", compare, "0 != length(var.a)", ""},
		{"⟨var.a == {}⟩", compare, "length(var.a) == 0", ""},
		{"⟨[] == []⟩", compare, "", ""},
		{"⟨var.a == [1]⟩", compare, "", ""},
		{"⟨var.a < []⟩", compare, "", ""},
		{"⟨var.a == /* why */ []⟩", compare, "length(var.a) == /* why */ 0", ""},
		{"⟨var.a == [ /* why */ ]⟩", compare, "", ""},

		{"try(\"a\", ⟨\"b\"⟩)", try, "\"a\"", ""},
		{"core::try([1], ⟨2⟩, 3)", try, "[1]", ""},
		{"try(-1, ⟨2⟩)", try, "(-1)", ""},
		{"try(var.a, \"a\", ⟨\"b\"⟩, \"c\")", try, "try(var.a, \"a\")", ""},
		{"try(var.a, ⟨\"b\"⟩)", try, "", ""},
		{"try(\"a\", ⟨var.b⟩)", try, "", ""},
		{"try(var.a, \"a\", ⟨\"b\"⟩, var.c)", try, "", ""},
		{"try(\"a\", ⟨\"b\"⟩...)", try, "", ""},
		{"try(\"a\", /* why */ ⟨\"b\"⟩)", try, "", ""},
		{"try(/* why */ \"a\", ⟨\"b\"⟩)", try, "", ""},

		{"lookup({ a = 1 }, \"a\", ⟨2⟩)", lookup, "({ a = 1 })[\"a\"]", ""},
		{"lookup({ a = 1 }, \"b\", ⟨2⟩)", lookup, "", ""},
		{"lookup({ a = 1 }, null, ⟨2⟩)", lookup, "", ""},
		{"lookup({ a = 1 }, 1, ⟨2⟩)", lookup, "", ""},
		{"lookup({ a = 1 }, var.k, ⟨2⟩)", lookup, "", ""},
		{"lookup(var.a, \"a\", ⟨2⟩)", lookup, "", ""},
		{"lookup([1], \"a\", ⟨2⟩)", lookup, "", ""},
		{"lookup({ a = 1 }, \"a\", ⟨var.b⟩)", lookup, "", ""},
		{"lookup({ a = var.b }, \"a\", ⟨2⟩)", lookup, "", ""},
		{"lookup({ (var.k) = 1 }, \"a\", ⟨2⟩)", lookup, "", ""},
		{"lookup(⟨{ a = 1 }⟩, \"a\")", lookup, "", ""},

		{"⟨tostring(\"a\")⟩", convert, "\"a\"", ""},
		{"⟨core::tonumber(-1)⟩", convert, "(-1)", ""},
		{"⟨toset(var.a)⟩", convert, "var.a", ""},
		{"⟨tostring(var.a, 1)⟩", convert, "", ""},
		{"⟨tostring(var.a...)⟩", convert, "", ""},
		{"⟨upper(\"a\")⟩", convert, "", ""},
		{"⟨tolist(/* why */ var.a)⟩", convert, "", ""},

		{"1 == 1 ? \"a\" : ⟨\"b\"⟩", branch, "\"a\"", ""},
		{"1 != 1 ? ⟨\"a\"⟩ : \"b\"", branch, "\"b\"", ""},
		{"(1 == 2) ? ⟨[1]⟩ : [2]", branch, "[2]", ""},
		{"var.a == 1 ? \"a\" : ⟨\"b\"⟩", branch, "", ""},
		{"1 == var.a ? \"a\" : ⟨\"b\"⟩", branch, "", ""},
		{"1 < 2 ? \"a\" : ⟨\"b\"⟩", branch, "", ""},
		{"true ? \"a\" : ⟨\"b\"⟩", branch, "", ""},
		{"1 == 1 ? 1 : ⟨\"b\"⟩", branch, "", ""},
		{"1 == 1 ? var.a : ⟨\"b\"⟩", branch, "", ""},
		{"1 == 1 ? \"a\" : ⟨var.b⟩", branch, "", ""},

		{"⟨\"1\"⟩", coerce, "tonumber(\"1\")", "string number"},
		{"⟨1⟩", coerce, "tostring(1)", "number string"},
		{"⟨-1⟩", coerce, "tostring(-1)", "number string"},
		{"⟨\"true\"⟩", coerce, "tobool(\"true\")", "string bool"},
		{"⟨\"a\"⟩", coerce, "", "string number"},
		{"⟨\"1\"⟩", coerce, "", "number string"},
		{"⟨\"1\"⟩", coerce, "", "string string"},
		{"⟨\"1\"⟩", coerce, "", "string list"},
		{"⟨null⟩", coerce, "", "dynamic string"},
		{"⟨[]⟩", coerce, "", "tuple string"},
		{"⟨var.a⟩", coerce, "", "number string"},
		{"var.a ? ⟨1⟩ : \"a\"", coerce, "var.a ? tostring(1) : \"a\"", "number string"},
		{"var.a ? ⟨\"1\"⟩ : 2", coerce, "", "string number"},
		{"var.a ? ⟨1⟩ : 2", coerce, "", "number string"},
		{"var.a ? ⟨1⟩ : var.b", coerce, "", "number string"},
		{"var.a ? ⟨1⟩ : null", coerce, "", "number string"},
		{"var.a ? ⟨1⟩ : []", coerce, "", "number string"},

		{"{ a = 1, b = 2, ⟨a⟩ = 3 }", dup, "{ b = 2, a = 3 }", ""},
		{"{ a = 1, a = 2, ⟨a⟩ = 3 }", dup, "{ a = 3 }", ""},
		{"{ a = 1, ⟨a⟩ = 2, a = 3 }", dup, "", ""},
		{"{ ⟨a⟩ = 1, b = 2 }", dup, "", ""},
		{"{ a = var.b, ⟨a⟩ = 3 }", dup, "", ""},
		{"{ a = 1, ⟨a⟩ = 3, (var.k) = 2 }", dup, "", ""},
		{"{ a = 1, /* why */ b = 2, ⟨a⟩ = 3 }", dup, "", ""},
		{"{ a = 1, b = 2, /* why */ ⟨a⟩ = 3 }", dup, "{ b = 2, /* why */ a = 3 }", ""},
		{"{ a = 1, /* why */ ⟨a⟩ = 3 }", dup, "", ""},
	} {
		src, spans := marked("x = " + c.src)
		d := analysis.Diagnostic{Code: c.code, IdentityConversion: true}
		d.Actual, d.Expected, _ = strings.Cut(c.types, " ")
		findings := []finding{{diagnostic: d, site: spans[0]}}
		parse("main.tf", src).unsafe(t.Context(), findings)
		got := ""
		if len(findings[0].changes) != 0 {
			got = strings.TrimPrefix(patched(t, src, findings[0].changes), "x = ")
		}
		if got != c.want {
			t.Errorf("%s %s %s: got %q, want %q", c.code, c.src, c.types, got, c.want)
		}
		// A finding of another code at the same place selects nothing.
		other := []finding{{diagnostic: analysis.Diagnostic{Code: "TFCK_EXTRA"}, site: spans[0]}}
		if parse("main.tf", src).unsafe(t.Context(), other); other[0].changes != nil {
			t.Errorf("%s: edited for another code: %v", c.src, other[0].changes)
		}
	}
	src, spans := marked("x = ⟨tostring(\"a\")⟩")
	findings := []finding{{diagnostic: analysis.Diagnostic{Code: convert}, site: spans[0]}}
	if parse("main.tf", src).unsafe(t.Context(), findings); findings[0].changes != nil {
		t.Error("removed a conversion that changes the type")
	}
}

func TestQuotedNames(t *testing.T) {
	for _, c := range []struct {
		raw, key, want string // an empty want means no name
		bracket        bool
	}{
		{`"a"`, "", "a", false}, {`"ab-c"`, "", "ab-c", false},
		{`""`, "", "", false}, {`"`, "", "", false}, {`ab`, "", "", false}, {`"ab`, "", "", false}, {`ab"`, "", "", false}, {`"a b"`, "", "", false},
		{`["a"]`, "a", "a", true}, {"[\n\t\"a\"\r ]", "a", "a", true}, {`["a"]`, "b", "", true},
		{`[""]`, "", "", true}, {`[0]`, "0", "", true}, {`a["a"]`, "a", "", true}, {`("a")`, "a", "", true}, {`["a")`, "a", "", true}, {`[ab]`, "ab", "", true}, {`[]`, "", "", true},
	} {
		src := syntax{text: "x = " + c.raw}
		r, ok := src.quoted(Span{4, len(src.text)}, c.bracket, c.key)
		got := ""
		if ok {
			got = src.text[r.Start:r.End]
		}
		if got != c.want {
			t.Errorf("%q: got %q, want %q", c.raw, got, c.want)
		}
	}
}
