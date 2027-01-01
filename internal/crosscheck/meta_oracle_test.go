package crosscheck

import (
	"maps"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	hcljson "github.com/hashicorp/hcl/v2/json"
	"github.com/zclconf/go-cty/cty"
)

// Check the rewrites with HCL itself, without tfck's parser or evaluator.
func TestMetaRewriteOracle(t *testing.T) {
	src := metaTree{"main.tf": `variable "input" { type = string }
resource "terraform_data" "entry" { input = 1 }
output "number" { value = terraform_data.entry.input + 2 * 3 }
output "text" {
  value = "α ${var.input}\n"
}
output "heredoc" {
  value = <<-TEXT
    row
    TEXT
}
`}
	entry := cty.ObjectVal(map[string]cty.Value{"entry": cty.ObjectVal(map[string]cty.Value{"input": cty.NumberIntVal(1)})})
	ctx := &hcl.EvalContext{Variables: map[string]cty.Value{
		"terraform_data": entry, "resource": cty.ObjectVal(map[string]cty.Value{"terraform_data": entry}),
		"var": cty.ObjectVal(map[string]cty.Value{"input": cty.StringVal("😀"), "fresh": cty.StringVal("😀")}),
	}}
	for _, how := range []string{"parens", "operand", "long", "json", "split", "join", "reverse", "rename", "comments", "strings", "defaults"} {
		t.Run(how, func(t *testing.T) {
			w := metaRewrites(src, how, "input", "fresh")
			if maps.Equal(src, w.files) {
				t.Fatal("rewrite did not apply")
			}
			observed := map[string]cty.Value{}
			for name, text := range w.files {
				parse := hcljson.Parse
				if !strings.HasSuffix(name, ".json") {
					parse = func(b []byte, name string) (*hcl.File, hcl.Diagnostics) {
						return hclsyntax.ParseConfig(b, name, hcl.InitialPos)
					}
				}
				f, ds := parse([]byte(text), name)
				if ds.HasErrors() {
					t.Fatal(ds)
				}
				body, _, ds := f.Body.PartialContent(&hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{{Type: "output", LabelNames: []string{"name"}}}})
				if ds.HasErrors() {
					t.Fatal(ds)
				}
				for _, b := range body.Blocks {
					a, ds := b.Body.JustAttributes()
					if ds.HasErrors() || a["value"] == nil {
						t.Fatalf("output %q: %s", b.Labels[0], ds)
					}
					v, ds := a["value"].Expr.Value(ctx)
					if ds.HasErrors() {
						t.Fatal(ds)
					}
					observed[b.Labels[0]] = v
					at := b.DefRange.Start.Byte
					p := w.pos[name][at]
					if p.file != "main.tf" || !strings.HasPrefix(src[p.file][p.byte:], "output ") {
						t.Fatalf("bad output anchor: %s+%d -> %+v", name, at, p)
					}
				}
			}
			want := map[string]cty.Value{"number": cty.NumberIntVal(7), "text": cty.StringVal("α 😀\n"), "heredoc": cty.StringVal("row\n")}
			if !maps.EqualFunc(observed, want, func(a, b cty.Value) bool { return a.RawEquals(b) }) {
				t.Fatalf("expected %v, got %v", want, observed)
			}
		})
	}
}
