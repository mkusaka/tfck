package analysis

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
	hcljson "github.com/hashicorp/hcl/v2/json"
	"github.com/zclconf/go-cty/cty"
)

func FuzzResourceReferenceRewrite(f *testing.F) {
	for _, seed := range []string{
		"resource.terraform_data.r.id", "resource.terraform_data[0]", "resource[0].r", "resource.a", "x.r", "[for resource in [] : resource.a.b]",
	} {
		f.Add(seed, uint16(0))
	}
	f.Fuzz(func(t *testing.T, src string, n uint16) {
		if len(src) > 1024 {
			t.Skip()
		}
		ref := fmt.Sprintf("example.a%d.output", n)
		generated := "a = resource." + ref + "\nb = [for resource in [] : resource." + ref + "]\nc = resource." + ref + "\n"
		f, ds := hclsyntax.ParseConfig([]byte(generated), "main.tf", hcl.InitialPos)
		if ds.HasErrors() {
			t.Fatal(ds)
		}
		body := f.Body.(*hclsyntax.Body)
		shortenResourceReferences(body)
		for name, want := range map[string]string{"a": ref, "b": "resource." + ref, "c": ref} {
			e := body.Attributes[name].Expr
			if loop, ok := e.(*hclsyntax.ForExpr); ok {
				e = loop.ValExpr
			}
			tr, ds := hcl.AbsTraversalForExpr(e)
			if ds.HasErrors() {
				t.Fatal(ds)
			}
			parts := []string{tr.RootName()}
			for _, step := range tr[1:] {
				parts = append(parts, traversalName(step))
			}
			if got := strings.Join(parts, "."); got != want {
				t.Fatalf("%s: got %q, want %q", name, got, want)
			}
		}
		f, ds = hclsyntax.ParseConfig([]byte("a = "+src+"\n"), "main.tf", hcl.InitialPos)
		if ds.HasErrors() {
			return
		}
		body = f.Body.(*hclsyntax.Body)
		references := func() []hcl.Range {
			var ends []hcl.Range
			_ = hclsyntax.VisitAll(body, func(n hclsyntax.Node) hcl.Diagnostics {
				if x, ok := n.(*hclsyntax.ScopeTraversalExpr); ok {
					ends = append(ends, x.Traversal[len(x.Traversal)-1].SourceRange())
				}
				return nil
			})
			slices.SortFunc(ends, func(a, b hcl.Range) int { return a.Start.Byte - b.Start.Byte })
			return ends
		}
		before := references()
		shortenResourceReferences(body)
		if !slices.Equal(before, references()) {
			t.Fatal("shortening changed the final step of a traversal")
		}
	})
}

func FuzzMetadataParsers(f *testing.F) {
	for _, seed := range []string{"when", "p.alias", "p[\"label\"]", `"${var.setting}"`, `"continue"`, "child_override.tf.json", "# Ʃ"} {
		f.Add(seed, uint8(1))
	}
	f.Fuzz(func(t *testing.T, src string, n uint8) {
		if len(src) > 1024 {
			t.Skip()
		}
		field := fmt.Sprintf("field_%d", n)
		alias := fmt.Sprintf("sample.%s", field)
		if got := providerRef(block2Expr(t, alias)); got != alias {
			t.Fatalf("provider alias: got %q want %q", got, alias)
		}
		if got := keywordOf(block2Expr(t, fmt.Sprintf("%q", field))); got != field {
			t.Fatalf("quoted keyword: got %q want %q", got, field)
		}
		schema := languageSchema(field+"! optional", "entry:name unlabelled")
		if len(schema.Attributes) != 2 || schema.Attributes[0].Name != field || !schema.Attributes[0].Required || schema.Attributes[1].Required ||
			len(schema.Blocks) != 2 || !slices.Equal(schema.Blocks[0].LabelNames, []string{"name"}) || len(schema.Blocks[1].LabelNames) != 0 {
			t.Fatalf("misread metadata schema: %+v", schema)
		}
		name := filepath.Base(src)
		want := name == "override.tf" || name == "override.tf.json" || strings.HasSuffix(name, "_override.tf") || strings.HasSuffix(name, "_override.tf.json")
		if IsOverrideFile(src) != want {
			t.Fatalf("wrong override classification for %q", src)
		}
		for _, parse := range []func() (hcl.Expression, hcl.Diagnostics){
			func() (hcl.Expression, hcl.Diagnostics) {
				return hclsyntax.ParseExpression([]byte(src), "main.tf", hcl.InitialPos)
			},
			func() (hcl.Expression, hcl.Diagnostics) { return hcljson.ParseExpression([]byte(src), "main.tf.json") },
		} {
			if e, ds := parse(); !ds.HasErrors() {
				_ = providerRef(e)
				_ = keywordOf(e)
				_, _, _ = jsonExpression(e)
			}
		}
	})
}

func FuzzReplacementTemplate(f *testing.F) {
	f.Add("blue", `"blue-${var.name}"`)
	f.Add("", `"${var.name}-db-${var.zone}"`)
	f.Add("${safe}", `"${local.name}-${var.zone}"`)
	f.Add("a\x00b", `"${lower(var.name)}-db"`)
	f.Fuzz(func(t *testing.T, suffix, src string) {
		if len(suffix)+len(src) > 1024 {
			t.Skip()
		}
		part := string(hclwrite.TokensForValue(cty.StringVal("x" + suffix)).Bytes())
		tmpl := `"${var.name}` + part[1:]
		a, ok := templateText(nil, block2Expr(t, tmpl))
		b, ok2 := templateText(nil, block2Expr(t, "("+tmpl+")"))
		c, ok3 := templateText(nil, block2Expr(t, strings.Replace(tmpl, "var.name", "var.other", 1)))
		d, ok4 := templateText(nil, block2Expr(t, strings.TrimSuffix(tmpl, `"`)+`z"`))
		if !ok || !ok2 || !ok3 || !ok4 || a != b || a.literals != c.literals || a.references == c.references || a.literals == d.literals || a.references != d.references {
			t.Fatalf("template parts do not track text and references independently: %q", tmpl)
		}
		if e, ds := hclsyntax.ParseExpression([]byte(src), "main.tf", hcl.InitialPos); !ds.HasErrors() {
			_, _ = templateText(nil, e)
		}
	})
}
