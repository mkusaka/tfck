package lsp

import (
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/mkusaka/tfck/internal/builtin"
)

// format lays out native syntax as terraform fmt does. Text that does not
// parse stays as it is.
func format(name string, doc *document) []object {
	if strings.HasSuffix(name, ".json") {
		return nil
	}
	if _, ds := hclsyntax.ParseConfig([]byte(doc.text), name, hcl.InitialPos); ds.HasErrors() {
		return nil
	}
	text := string(hclwrite.Format([]byte(doc.text)))
	if text == doc.text {
		return []object{}
	}
	return []object{{"range": doc.extent(0, len(doc.text)), "newText": text}}
}

// signature describes the function call around a position.
func signature(doc *document, q params) any {
	pos, ok := doc.offset(q.Position, true)
	if !ok {
		return nil
	}
	tokens, _ := hclsyntax.LexConfig([]byte(doc.text[:pos]), "", hcl.InitialPos)
	depth, active := 0, 0
	for _, token := range slices.Backward(tokens) {
		switch token.Type {
		case hclsyntax.TokenCParen, hclsyntax.TokenCBrack, hclsyntax.TokenCBrace, hclsyntax.TokenTemplateSeqEnd:
			depth++
		case hclsyntax.TokenOBrack, hclsyntax.TokenOBrace, hclsyntax.TokenTemplateInterp, hclsyntax.TokenTemplateControl:
			if depth == 0 {
				active = 0 // Commas inside this literal separate its elements.
				continue
			}
			depth--
		case hclsyntax.TokenComma:
			if depth == 0 {
				active++
			}
		case hclsyntax.TokenOParen:
			if depth > 0 {
				depth--
				continue
			}
			i := token.Range.Start.Byte
			name := doc.text[len(strings.TrimRightFunc(doc.text[:i], func(r rune) bool { return !separator(r) })):i]
			f, ok := builtin.Functions("")[name]
			if !ok {
				return nil
			}
			var labels []string
			params := []object{}
			for _, p := range f.Params() {
				labels = append(labels, p.Name+": "+p.Type.FriendlyName())
			}
			if p := f.VarParam(); p != nil {
				labels = append(labels, p.Name+"...: "+p.Type.FriendlyName())
				active = min(active, len(labels)-1)
			}
			for _, label := range labels {
				params = append(params, object{"label": label})
			}
			return object{"signatures": []object{{"label": name + "(" + strings.Join(labels, ", ") + ")", "parameters": params}}, "activeSignature": 0, "activeParameter": active}
		}
	}
	return nil
}
