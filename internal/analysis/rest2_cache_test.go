package analysis

import (
	"slices"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

func TestRest2MemoIsolation(t *testing.T) {
	var memo syntaxMemo
	for i, src := range []string{`{"locals":{"a":1}}`, `{"locals":{"a":2}}`} {
		f, ds := hclparse.NewParser().ParseJSON([]byte(src), "main.tf.json")
		if ds.HasErrors() {
			t.Fatal(ds)
		}
		b := memo.blocksOf(f.Body, "locals")
		if len(b) != 1 {
			t.Fatalf("locals blocks: %v", b)
		}
		v, ds := attributes(b[0].Body)["a"].Expr.Value(nil)
		if ds.HasErrors() || !v.RawEquals(cty.NumberIntVal(int64(i+1))) {
			t.Errorf("JSON body %d borrowed a different body's attributes: %v, %s", i, v, ds)
		}
	}
	for _, wrapped := range []bool{true, false} {
		e := valuesExpr(t, `[provider::ex::call(var.x)]`)
		if wrapped {
			e = projectedExpr{Expression: e.(hclsyntax.Expression)}
		}
		for range 2 {
			if s := memo.syntaxOf(e); !s.providerCalls || len(s.variables) != 1 || s.variables[0].RootName() != "var" {
				t.Errorf("wrapped=%t: incorrect syntax facts: %+v", wrapped, s)
			}
		}
	}
}

func FuzzRest2SyntaxSnapshots(f *testing.F) {
	f.Add(`locals { x = "a${var.x}" }`, `locals { x = "a${var.y}" }`)
	f.Add(`locals { x = 3 }`, `locals { x = 8 }`)
	f.Add(`locals { x = "雪" }`, `locals { x = ! }`)
	f.Add(`locals { x = false }`, `locals { x = null }`)
	f.Add(`output "a" { value = true }`, "locals {\n x = 1\n nested {}\n}")
	f.Fuzz(func(t *testing.T, original, updated string) {
		if len(original)+len(updated) > 768 {
			return
		}
		const name = "main.tf"
		var cache SyntaxCache
		for _, text := range []string{original, updated, updated, original} {
			src := []byte(text)
			parse := func() (*hcl.File, hcl.Diagnostics) { return hclsyntax.ParseConfig(src, name, hcl.InitialPos) }
			wantFile, wantDiagnostics := parse()
			got := cache.parse(name, src, parse)
			if got.diagnostics.Error() != wantDiagnostics.Error() || (got.file == nil) != (wantFile == nil) || got.file != nil && string(got.file.Bytes) != text {
				t.Fatalf("stale snapshot for %q: %s, want %s", src, got.diagnostics, wantDiagnostics)
			}
			if got.file == nil || wantDiagnostics.HasErrors() {
				continue
			}
			body := got.file.Body.(*hclsyntax.Body)
			for b, literals := range got.literals {
				if !slices.ContainsFunc(body.Blocks, func(block *hclsyntax.Block) bool {
					return block.Body == b && block.Type == "locals" && len(b.Blocks) == 0
				}) {
					t.Fatal("cached bindings do not belong to a locals block")
				}
				for _, lit := range literals {
					v, ds := lit.value.expr.Value(nil)
					if ds.HasErrors() || !v.RawEquals(lit.value.val) || lit.value.pos != lit.value.expr.Range() {
						t.Errorf("cached local %s: %v; evaluating gives %v, %s", lit.key, lit.value.val, v, ds)
					}
				}
			}
		}
	})
}
