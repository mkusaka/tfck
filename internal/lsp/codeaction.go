package lsp

import (
	"context"
	"encoding/json"
	"hash/maphash"
	"slices"
	"strconv"
	"strings"

	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/fix"
)

const quickFix = "quickfix"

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
	var requests []fix.NameRequest
	for _, raw := range p.Context.Diagnostics {
		if ctx.Err() != nil {
			return result
		}
		var d struct {
			Range        span
			Source, Code string
			Data         struct{ Suggestion, EditGuard string }
		}
		if json.Unmarshal(raw, &d) != nil || d.Source != "tfck" || d.Data.EditGuard == "" || !hclsyntax.ValidIdentifier(d.Data.Suggestion) ||
			d.Data.EditGuard != editGuard(doc, b, d.Range, d.Code, d.Data.Suggestion) {
			continue
		}
		a, ok := doc.offset(d.Range.Start, true)
		z, valid := doc.offset(d.Range.End, true)
		if !ok || !valid || a >= z || doc.extent(a, z) != d.Range {
			continue
		}
		code := ""
		switch d.Code {
		case "TFCK_REFERENCE", "TFCK_BLOCK", "TFCK_ARGUMENT":
			code = d.Code
		}
		requests = append(requests, fix.NameRequest{Span: fix.Span{Start: a, End: z}, Code: code, Suggestion: d.Data.Suggestion})
	}
	if len(requests) == 0 || ctx.Err() != nil {
		return result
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
			edits := []object{{"range": doc.extent(r.Start, r.End), "newText": suggestion}}
			edit := object{"changes": object{b.uri: edits}}
			if versioned {
				edit = object{"documentChanges": []object{{"textDocument": object{"uri": b.uri, "version": b.version}, "edits": edits}}}
			}
			result = append(result, object{"title": "Replace with " + suggestion, "kind": quickFix, "edit": edit})
		}
	}
	if len(result) == 1 {
		result[0]["isPreferred"] = true
	}
	return result
}
