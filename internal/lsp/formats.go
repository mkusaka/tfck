package lsp

import (
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	hjson "github.com/hashicorp/hcl/v2/json"
	"github.com/mkusaka/tfck/internal/analysis"
)

// IsInput identifies variable assignment documents, kept out of the
// configuration namespace even when edited beside declarations.
func IsInput(name string) bool {
	return strings.HasSuffix(name, ".tfvars") || strings.HasSuffix(name, ".tfvars.json")
}

func isConfig(name string) bool {
	return strings.HasSuffix(name, ".tf") || strings.HasSuffix(name, ".tf.json")
}

type eachScope struct {
	start, end int
	arg        *hcl.Attribute
	address    string
}

// JSON has no syntactic distinction between blocks and attributes. Decode
// only known block headers so object-valued arguments remain expressions.
var headers = hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{
	{Type: "locals"},
	{Type: "variable", LabelNames: []string{"name"}},
	{Type: "module", LabelNames: []string{"name"}},
	{Type: "output", LabelNames: []string{"name"}},
	{Type: "resource", LabelNames: []string{"type", "name"}},
	{Type: "data", LabelNames: []string{"type", "name"}},
	{Type: "ephemeral", LabelNames: []string{"type", "name"}},
	{Type: "action", LabelNames: []string{"type", "name"}},
	{Type: "provider", LabelNames: []string{"name"}},
	{Type: "check", LabelNames: []string{"name"}},
	{Type: "import"}, {Type: "removed"}, {Type: "moved"},
}}

func parse(name string, d *document) *index {
	idx := &index{document: d, input: IsInput(name), override: analysis.IsOverrideFile(name)}
	if !idx.input && !isConfig(name) {
		return idx
	}
	json := strings.HasSuffix(name, ".json")
	var f *hcl.File
	if json {
		f, _ = hjson.Parse([]byte(d.text), name)
	} else {
		f, _ = hclsyntax.ParseConfig([]byte(d.text), name, hcl.InitialPos)
	}
	if f == nil {
		return idx
	}
	if idx.input {
		attrs, _ := f.Body.JustAttributes()
		for _, a := range attrs {
			idx.named("var.", a.Name, a.NameRange, false, nil)
		}
	} else {
		content, _, _ := f.Body.PartialContent(&headers)
		for _, b := range content.Blocks {
			attrs, _ := b.Body.JustAttributes()
			if json {
				for _, a := range attrs {
					idx.references(a.Expr)
				}
			}
			var prefix string
			n := 0
			switch b.Type {
			case "locals":
				for _, a := range attrs {
					idx.named("local.", a.Name, a.NameRange, true, a.Expr)
				}
				continue
			case "variable":
				prefix = "var."
			case "module", "output":
				prefix = b.Type + "."
			case "resource", "data", "ephemeral", "action":
				n = 1
				if !hclsyntax.ValidIdentifier(b.Labels[0]) {
					continue
				}
				if b.Type != "resource" {
					prefix = b.Type + "."
				}
				prefix += b.Labels[0] + "."
			default:
				continue
			}
			s := idx.named(prefix, b.Labels[n], b.LabelRanges[n], true, nil)
			if s == nil {
				continue
			}
			s.attrs = attrs
			s.contractFromAttrs()
			if a := attrs["for_each"]; a != nil {
				start, end := a.Range.Start.Byte, a.Range.End.Byte
				for _, attr := range attrs {
					start = min(start, attr.Range.Start.Byte)
					end = max(end, attr.Range.End.Byte)
				}
				if body, ok := b.Body.(*hclsyntax.Body); ok {
					start, end = body.SrcRange.Start.Byte, body.SrcRange.End.Byte
				}
				idx.scopes = append(idx.scopes, eachScope{start, end, a, s.name})
			}
		}
		if body, ok := f.Body.(*hclsyntax.Body); ok {
			hclsyntax.VisitAll(body, func(node hclsyntax.Node) hcl.Diagnostics {
				if a, ok := node.(*hclsyntax.Attribute); ok {
					idx.references(a.Expr)
				}
				return nil
			})
		}
	}
	return idx.finish()
}

// Never issue an edit against a decoded JSON offset that does not match
// the raw source, for example after an escape in an interpolated string.
func (idx *index) named(prefix, name string, r hcl.Range, decl bool, e hcl.Expression) *symbol {
	a, z := r.Start.Byte, r.End.Byte
	if !hclsyntax.ValidIdentifier(name) || a < 0 || z <= a || z > len(idx.text) {
		return nil
	}
	if z-a >= 2 && idx.text[a] == '"' && idx.text[z-1] == '"' {
		a++
		z--
	}
	if idx.text[a:z] != name {
		return nil
	}
	idx.symbols = append(idx.symbols, symbol{name: prefix + name, start: a, end: z, decl: decl, expr: e})
	return &idx.symbols[len(idx.symbols)-1]
}
