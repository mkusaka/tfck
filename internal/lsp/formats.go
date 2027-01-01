package lsp

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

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

func isTest(name string) bool { return strings.HasSuffix(name, ".tftest.hcl") }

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
	if isTest(name) {
		return idx.parseTest(name)
	}
	if !idx.input && !isConfig(name) {
		return idx
	}
	json := strings.HasSuffix(name, ".json")
	var f *hcl.File
	if json {
		f, _ = hjson.Parse([]byte(d.text), name)
		idx.escaped = escapedStrings(d.text)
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
					if b.Type == "locals" || !idx.providerReference(a.Name, a.Expr) {
						idx.references(a.Expr)
					}
					if b.Type != "locals" {
						idx.staticReferences(a.Name, a.Expr)
					}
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
			case "moved", "removed":
				if body, ok := b.Body.(*hclsyntax.Body); ok {
					idx.state = append(idx.state, extentRange{body.SrcRange.Start.Byte, body.SrcRange.End.Byte})
				} else {
					for _, a := range attrs {
						idx.state = append(idx.state, extentRange{a.Range.Start.Byte, a.Range.End.Byte})
					}
				}
				continue
			case "provider":
				idx.provider(b, attrs)
				continue
			case "module", "output":
				prefix = b.Type + "."
				if b.Type == "module" {
					idx.call(b.Labels[0], attrs)
				}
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
			if a := attrs["count"]; a != nil && attrs["for_each"] == nil {
				if body, ok := b.Body.(*hclsyntax.Body); ok {
					idx.counts = append(idx.counts, eachScope{body.SrcRange.Start.Byte, body.SrcRange.End.Byte, a, s.name})
				}
			}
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
				switch x := node.(type) {
				case *hclsyntax.Attribute:
					if !idx.providerReference(x.Name, x.Expr) {
						idx.references(x.Expr)
					}
				case *hclsyntax.FunctionCallExpr:
					idx.filePath(x)
				case *hclsyntax.SplatExpr:
					idx.splat(x)
				}
				return nil
			})
		}
	}
	return idx.finish()
}

var jsonString = regexp.MustCompile(`"(?:[^"\\\n]|\\.)*"`)

func escapedStrings(text string) (out []extentRange) {
	if !strings.Contains(text, `\`) {
		return nil
	}
	for _, at := range jsonString.FindAllStringIndex(text, -1) {
		if strings.Contains(text[at[0]:at[1]], `\`) {
			out = append(out, extentRange{at[0] + 1, at[1] - 1})
		}
	}
	return out
}

// rawOffset finds the source of a byte in a template inside a JSON string. The
// parser counts from the start of the string as if it had no escapes.
func (idx *index) rawOffset(pos int) int {
	i, _ := slices.BinarySearchFunc(idx.escaped, pos, func(r extentRange, pos int) int { return r.end - pos })
	if i == len(idx.escaped) || pos <= idx.escaped[i].start {
		return pos
	}
	at := idx.escaped[i]
	for decoded := at.start; decoded < pos && at.start < at.end; {
		size := 1
		if idx.text[at.start] == '\\' {
			size = 2
			if idx.text[at.start+1] == 'u' {
				size = 6
				if at.start+12 <= at.end && utf16.IsSurrogate(hexRune(idx.text[at.start+2:at.start+6])) {
					size = 12
				}
			}
			var s string
			if at.start+size > at.end || json.Unmarshal([]byte(`"`+idx.text[at.start:at.start+size]+`"`), &s) != nil {
				return pos
			}
			decoded += len(s)
		} else {
			decoded++
		}
		at.start += size
	}
	return at.start
}

func hexRune(digits string) rune {
	n, _ := strconv.ParseUint(digits, 16, 16)
	return rune(n)
}

// Never issue an edit against a decoded JSON offset that does not match
// the raw source, for example after an escape in an interpolated string.
func (idx *index) named(prefix, name string, r hcl.Range, decl bool, e hcl.Expression) *symbol {
	a, z, ok := idx.raw(name, r)
	if !ok || !hclsyntax.ValidIdentifier(name) {
		return nil
	}
	idx.symbols = append(idx.symbols, symbol{name: prefix + name, start: a, end: z, decl: decl, expr: e})
	return &idx.symbols[len(idx.symbols)-1]
}

// raw finds the source span of a decoded name or string, without quotes.
func (idx *index) raw(text string, r hcl.Range) (start, end int, ok bool) {
	a, z := idx.rawOffset(r.Start.Byte), idx.rawOffset(r.End.Byte)
	if a < 0 || z <= a || z > len(idx.text) {
		return 0, 0, false
	}
	if z-a >= 2 && idx.text[a] == '"' && idx.text[z-1] == '"' {
		a++
		z--
	}
	return a, z, idx.text[a:z] == text
}
