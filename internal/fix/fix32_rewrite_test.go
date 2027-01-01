package fix

import (
	"testing"

	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/zclconf/go-cty/cty"
)

func TestStaticKeyRequiresKnownUnmarkedLiteral(t *testing.T) {
	for _, tc := range []struct {
		name string
		v    cty.Value
		ok   bool
	}{
		{"literal", cty.StringVal("item"), true},
		{"unknown", cty.UnknownVal(cty.String), false},
		{"marked", cty.StringVal("item").Mark("sensitive"), false},
		{"invalid interpolation", cty.NullVal(cty.String), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			template := &hclsyntax.TemplateExpr{Parts: []hclsyntax.Expression{&hclsyntax.LiteralValueExpr{Val: tc.v}}}
			key := &hclsyntax.ObjectConsKeyExpr{Wrapped: template}
			got, ok := staticKey(key)
			if ok != tc.ok || ok && got != "item" {
				t.Errorf("static key = %q, %v", got, ok)
			}
			if !tc.ok && constantValue(template) != cty.NilVal {
				t.Error("treated an invalid or nonliteral value as a usable constant")
			}
		})
	}
}

func TestNameTargetsDoNotRenameComputedObjectKeys(t *testing.T) {
	for _, key := range []string{`1 + 2`, `10`, `(var.key)`} {
		text, spans := marked("x = { ⟨" + key + "⟩ = true }")
		got := NameTargets(t.Context(), "main.tf", text, []NameRequest{{spans[0], "TFCK_EXTRA", "name"}})
		if len(got) != 1 || got[0].Start < got[0].End {
			t.Errorf("computed key %s: offered edit %v", key, got)
		}
	}
}

func TestRenameChecksOtherKeysOnly(t *testing.T) {
	for _, tc := range []struct {
		object, candidate string
		collision         bool
	}{
		{`{ item = 1, other = 2 }`, "item", false},
		{`{ item = 1, other = 2 }`, "other", true},
		{`{ item = 1, "other-${2}" = 2 }`, "renamed", true},
	} {
		src := parse("main.tf", "x = "+tc.object)
		if src.body == nil {
			t.Fatal(tc.object)
		}
		obj := src.body.Attributes["x"].Expr.(*hclsyntax.ObjectConsExpr)
		if got := keyCollision(obj, obj.Items[0].KeyExpr, tc.candidate); got != tc.collision {
			t.Errorf("rename to %q in %s: collision = %v, want %v", tc.candidate, tc.object, got, tc.collision)
		}
	}
}

func TestUnsafePruningKeepsComputations(t *testing.T) {
	for _, tc := range []struct{ expr, code string }{
		{`1 == 1 ? var.a : ⟨var.b⟩`, "TFCK_NULL_BRANCH"},
		{`1 == 1 + 0 ? "a" : ⟨"b"⟩`, "TFCK_NULL_BRANCH"},
		{`1 + 0 == 1 ? "a" : ⟨"b"⟩`, "TFCK_NULL_BRANCH"},
		{`try({ ("item") = 1 }, ⟨2⟩)`, "TFCK_TRY"},
		{`try({ item = 1 + 2 }, ⟨3⟩)`, "TFCK_TRY"},
	} {
		src, spans := marked("x = " + tc.expr)
		findings := []finding{{site: spans[0], diagnostic: analysis.Diagnostic{Code: tc.code}}}
		parse("main.tf", src).unsafe(t.Context(), findings)
		if len(findings[0].changes) != 0 {
			t.Errorf("%s: proposed deleting a computation: %v", tc.expr, findings[0].changes)
		}
	}
}

func TestUnsafeRejectsTypedNullInputs(t *testing.T) {
	for _, code := range []string{"TFCK_LOOKUP", "TFCK_COERCE"} {
		t.Run(code, func(t *testing.T) {
			var value *hclsyntax.LiteralValueExpr
			var src syntax
			var spans []Span
			d := analysis.Diagnostic{Code: code}
			if code == "TFCK_LOOKUP" {
				text, site := marked(`x = lookup({ "" = 1 }, null, ⟨2⟩)`)
				src, spans = parse("main.tf", text), site
				value = src.body.Attributes["x"].Expr.(*hclsyntax.FunctionCallExpr).Args[1].(*hclsyntax.LiteralValueExpr)
				value.Val = cty.NullVal(cty.String)
			} else {
				text, site := marked(`x = ⟨null⟩`)
				src, spans = parse("main.tf", text), site
				value = src.body.Attributes["x"].Expr.(*hclsyntax.LiteralValueExpr)
				value.Val = cty.NullVal(cty.Number)
				d.Actual, d.Expected = "number", "string"
			}
			findings := []finding{{site: spans[0], diagnostic: d}}
			src.unsafe(t.Context(), findings)
			if len(findings[0].changes) != 0 {
				t.Errorf("edited a null input: %v", findings[0].changes)
			}
		})
	}
}

func TestUnsafeConditionalDoesNotDiscardMarksOrUnknowns(t *testing.T) {
	for _, value := range []cty.Value{cty.UnknownVal(cty.Number), cty.NumberIntVal(1).Mark("sensitive")} {
		text, spans := marked(`x = 1 == 1 ? "a" : ⟨"b"⟩`)
		src := parse("main.tf", text)
		cond := src.body.Attributes["x"].Expr.(*hclsyntax.ConditionalExpr)
		cond.Condition.(*hclsyntax.BinaryOpExpr).LHS.(*hclsyntax.LiteralValueExpr).Val = value
		findings := []finding{{site: spans[0], diagnostic: analysis.Diagnostic{Code: "TFCK_NULL_BRANCH"}}}
		src.unsafe(t.Context(), findings)
		if len(findings[0].changes) != 0 {
			t.Error("pruned a conditional without a known, unmarked condition")
		}
	}
}
