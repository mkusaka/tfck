package fix

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/zclconf/go-cty/cty"
)

func TestUnsafePreservesAdjacentCommentsAndEvaluation(t *testing.T) {
	for _, tc := range []struct{ expr, code, want string }{
		{"⟨var.a == /*note*/[]⟩", "TFCK_COMPARE", "length(var.a) == /*note*/0"},
		{"⟨var.a == []⟩/*note*/", "TFCK_COMPARE", "length(var.a) == 0/*note*/"},
		{"{ a = 1, b = 2, a = var.v, ⟨a⟩ = 3 }", "TFCK_DUPLICATE_KEY", ""},
		{"{ a = 1, b = 2, ⟨a⟩ = 3, b = 4 }", "TFCK_DUPLICATE_KEY", "{ b = 2, a = 3, b = 4 }"},
		{"try(-\"not a number\", ⟨1⟩)", "TFCK_TRY", ""},
		{"try(1, ⟨var.x⟩, 2)", "TFCK_TRY", ""},
		{"lookup({ a = 1 }, \"a\", ⟨-\"not a number\"⟩)", "TFCK_LOOKUP", ""},
		{"1 == 2 ? ⟨2⟩ : -1", "TFCK_NULL_BRANCH", "(-1)"},
		{"1 == 2 ? ⟨2⟩ : 1", "TFCK_NULL_BRANCH", "1"},
		{"-\"not a number\" == 1 ? 2 : ⟨3⟩", "TFCK_NULL_BRANCH", ""},
	} {
		src, ranges := marked("x = " + tc.expr)
		fs := []finding{{site: ranges[0], diagnostic: analysis.Diagnostic{Code: tc.code}}}
		parse("main.tf", src).unsafe(t.Context(), fs)
		got := ""
		if len(fs[0].changes) != 0 {
			got = strings.TrimPrefix(patched(t, src, fs[0].changes), "x = ")
			for _, c := range fs[0].changes {
				if c.Start == c.End && c.text == "" {
					t.Errorf("empty edit can conflict with another repair: %s: %v", tc.expr, c)
				}
			}
		}
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.expr, got, tc.want)
		}
	}
}

func TestUnsafeNeedsValidSourceAndValues(t *testing.T) {
	src, ranges := marked("x = try(1, ⟨2⟩)\nlocals {")
	fs := []finding{{site: ranges[0], diagnostic: analysis.Diagnostic{Code: "TFCK_TRY"}}}
	parse("main.tf", src).unsafe(t.Context(), fs)
	if len(fs[0].changes) != 0 {
		t.Fatal(fs[0].changes)
	}
	for _, v := range []cty.Value{cty.UnknownVal(cty.String), cty.StringVal("sensitive").Mark("sensitive"), cty.TupleVal([]cty.Value{cty.StringVal("sensitive").Mark("sensitive")})} {
		if got := constantValue(&hclsyntax.LiteralValueExpr{Val: v}); got != cty.NilVal {
			t.Fatal("unsafe rewrite accepted a marked or unknown value")
		}
	}
}

func TestNameTargetsLeaveComputedKeysAndNonStringLookup(t *testing.T) {
	for _, tc := range []struct{ src, code string }{
		{`x = lookup(m, ⟨1⟩, 2)`, "TFCK_HIDDEN_ATTRIBUTE"},
		{`x = { ⟨nmae⟩ = 1, 2 = 3 }`, "TFCK_EXTRA"},
	} {
		text, ranges := marked(tc.src)
		got := NameTargets(t.Context(), "main.tf", text, []NameRequest{{ranges[0], tc.code, "name"}})
		if got[0].Start < got[0].End {
			t.Fatalf("%s: unexpectedly offered edit at %v", tc.src, got)
		}
	}
}

func TestUnsafeCoercionNeedsMatchingFinding(t *testing.T) {
	src, spans := marked("x = ⟨\"1\"⟩")
	for _, d := range []analysis.Diagnostic{
		{Code: "TFCK_COERCE", Actual: "bool", Expected: "number"},
		{Code: "TFCK_COMPARE", Actual: "string", Expected: "number"},
	} {
		fs := []finding{{site: spans[0], diagnostic: d}}
		parse("main.tf", src).unsafe(t.Context(), fs)
		if len(fs[0].changes) != 0 {
			t.Fatal(d, fs[0].changes)
		}
	}
}

func TestPlanDoesNotCombineOverlappingSplices(t *testing.T) {
	const src = `locals { items = { a = { b = 1, b = 2 }, a = { b = 3 } } }
locals { item = { name = 1 } }
output "independent" { value = local.item.nmae }
`
	opt := planFiles(t, map[string]string{"main.tf": src})
	var notes strings.Builder
	got, err := Plan(t.Context(), opt, true, Limit{}, &notes)
	if err != nil || len(got.Edits) != 1 || got.Edits[0].Replacement != "name" || strings.Count(notes.String(), "overlapping edits") != 2 {
		t.Fatal(got.Edits, err, &notes)
	}
}

func FuzzUnsafeRewrite(f *testing.F) {
	f.Add(int64(1), int64(2), byte(0))
	f.Add(int64(0), int64(-2), byte(1))
	f.Add(int64(-5), int64(-5), byte(2))
	f.Add(int64(2), int64(0), byte(3))
	f.Fuzz(func(t *testing.T, a, b int64, kind byte) {
		a, b = a%1000000, b%1000000
		var text, code string
		var want cty.Value
		switch kind % 4 {
		case 0:
			text, code, want = fmt.Sprintf(`try(%d, ⟨%d⟩)`, a, b), "TFCK_TRY", cty.NumberIntVal(a)
		case 1:
			text, code, want = fmt.Sprintf(`lookup({ item = %d }, "item", ⟨%d⟩)`, a, b), "TFCK_LOOKUP", cty.NumberIntVal(a)
		case 2:
			text, code, want = fmt.Sprintf(`%d == %d ? ⟨%d⟩ : %d`, a, b, a, b), "TFCK_NULL_BRANCH", cty.NumberIntVal(b)
			if a == b {
				return
			}
		case 3:
			text, code = fmt.Sprintf(`{ item = %d, ⟨item⟩ = %d }`, a, b), "TFCK_DUPLICATE_KEY"
			want = cty.ObjectVal(map[string]cty.Value{"item": cty.NumberIntVal(b)})
		}
		src, spans := marked("x = " + text)
		fs := []finding{{site: spans[0], diagnostic: analysis.Diagnostic{Code: code}}}
		parse("main.tf", src).unsafe(t.Context(), fs)
		if len(fs[0].changes) == 0 {
			t.Fatalf("no rewrite for %s", text)
		}
		out := strings.TrimPrefix(patched(t, src, fs[0].changes), "x = ")
		expr, ds := hclsyntax.ParseExpression([]byte(out), "main.tf", hcl.InitialPos)
		if ds.HasErrors() {
			t.Fatal(ds)
		}
		got, ds := expr.Value(nil)
		if ds.HasErrors() || !got.RawEquals(want) {
			t.Fatalf("%s -> %s: %s, %v; want %s", text, out, got.GoString(), ds, want.GoString())
		}
	})
}
