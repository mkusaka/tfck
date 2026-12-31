package lsp

import (
	"context"
	"encoding/json"
	"hash/maphash"
	"slices"
	"strconv"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/fix"
)

const quickFix = "quickfix"
const ignoreAction = "tfck:ignore"

// Bind the diagnostic to its exact immutable buffer, even across a close
// and reopen that reuses the same version. The guard carries no source text.
func editGuard(doc *document, b buffer, r span, code, suggestion string) string {
	return strconv.FormatUint(maphash.Comparable(doc.fixSeed, struct {
		buffer
		span
		code, suggestion string
	}{b, r, code, suggestion}), 16)
}

func codeActions(ctx context.Context, name string, doc *document, b buffer, versioned bool, p params) []object {
	result := []object{}
	// shortcut: skip JSON edits, add them when escaped and raw offsets can be matched.
	if b.uri != p.TextDocument.URI || b.uri == "" || strings.HasSuffix(name, ".json") || name == ".terraform.lock.hcl" ||
		p.Context.Only != nil && !slices.Contains(p.Context.Only, quickFix) && !slices.Contains(p.Context.Only, "") {
		return result
	}
	action := func(title string, r span, text string) object {
		edits := []object{{"range": r, "newText": text}}
		edit := object{"changes": object{b.uri: edits}}
		if versioned {
			edit = object{"documentChanges": []object{{"textDocument": object{"uri": b.uri, "version": b.version}, "edits": edits}}}
		}
		return object{"title": title, "kind": quickFix, "edit": edit}
	}
	var requests []fix.NameRequest
	var ignores []object
	seen := map[struct {
		line int
		code string
	}]bool{}
	for _, raw := range p.Context.Diagnostics {
		if ctx.Err() != nil {
			return result
		}
		var d struct {
			Range        span
			Source, Code string
			Data         struct{ Suggestion, EditGuard, IgnoreGuard string }
		}
		if json.Unmarshal(raw, &d) != nil || d.Source != "tfck" {
			continue
		}
		a, ok := doc.offset(d.Range.Start, true)
		z, valid := doc.offset(d.Range.End, true)
		if !ok || !valid || a >= z || doc.extent(a, z) != d.Range {
			continue
		}
		if d.Data.IgnoreGuard != "" && d.Data.IgnoreGuard == editGuard(doc, b, d.Range, d.Code, ignoreAction) {
			line := d.Range.Start.Line
			key := struct {
				line int
				code string
			}{line, d.Code}
			if !seen[key] {
				seen[key] = true
				if text := ignoreText(doc, name, line, d.Code); text != "" {
					at := position{Line: line}
					ignores = append(ignores, action("Ignore "+d.Code+" on this line", span{at, at}, text))
				}
			}
		}
		if d.Data.EditGuard == "" || !hclsyntax.ValidIdentifier(d.Data.Suggestion) || d.Data.EditGuard != editGuard(doc, b, d.Range, d.Code, d.Data.Suggestion) {
			continue
		}
		code := ""
		switch d.Code {
		case "TFCK_REFERENCE", "TFCK_BLOCK", "TFCK_ARGUMENT":
			code = d.Code
		}
		requests = append(requests, fix.NameRequest{Span: fix.Span{Start: a, End: z}, Code: code, Suggestion: d.Data.Suggestion})
	}
	if ctx.Err() != nil {
		return result
	}
	if len(requests) == 0 {
		return append(result, ignores...)
	}
	targets := fix.NameTargets(ctx, name, doc.text, requests)
	// Repeated findings can point at the same token. Don't choose between
	// competing replacements or return the same edit twice.
	byToken := map[fix.Span]string{}
	var order []fix.Span
	for i, r := range targets {
		if ctx.Err() != nil {
			return result
		}
		if r.Start >= r.End {
			continue
		}
		suggestion := requests[i].Suggestion
		if prev, ok := byToken[r]; !ok {
			byToken[r] = suggestion
			order = append(order, r)
		} else if prev != suggestion {
			byToken[r] = ""
		}
	}
	for _, r := range order {
		if suggestion := byToken[r]; suggestion != "" {
			result = append(result, action("Replace with "+suggestion, doc.extent(r.Start, r.End), suggestion))
		}
	}
	if len(result) == 1 {
		result[0]["isPreferred"] = true
	}
	return append(result, ignores...)
}

func ignoreText(doc *document, name string, line int, code string) string {
	start := doc.lines[line]
	tail := doc.text[start:]
	indent := tail[:len(tail)-len(strings.TrimLeft(tail, " \t"))]
	eol := "\n"
	if strings.Contains(doc.text, "\r\n") {
		eol = "\r\n"
	}
	text := indent + "# " + ignoreAction + " " + code + eol
	// Don't insert text into a multi-line comment or template literal.
	tokens, _ := hclsyntax.LexConfig([]byte(doc.text[:start]+text+tail), name, hcl.InitialPos)
	if slices.ContainsFunc(tokens, func(t hclsyntax.Token) bool {
		return t.Type == hclsyntax.TokenComment && t.Range.Start.Byte == start+len(indent)
	}) {
		return text
	}
	return ""
}
