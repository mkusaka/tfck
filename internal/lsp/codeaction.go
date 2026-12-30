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

type byteSpan struct{ start, end int }

type fixSubject struct {
	byteSpan
	reference bool
}

type fixTarget struct {
	bytes byteSpan
	bare  bool // a traversal root or unquoted object key
	root  bool // a traversal root must not become a literal
}

func codeActions(ctx context.Context, name string, doc *document, b buffer, versioned bool, p params) []object {
	result := []object{}
	// shortcut: skip JSON edits, add them when escaped and raw offsets can be matched.
	if b.uri != p.TextDocument.URI || b.uri == "" || strings.HasSuffix(name, ".json") || name == ".terraform.lock.hcl" ||
		p.Context.Only != nil && !slices.Contains(p.Context.Only, quickFix) && !slices.Contains(p.Context.Only, "") {
		return result
	}
	type fix struct {
		subject    fixSubject
		suggestion string
	}
	var fixes []fix
	targets := map[fixSubject]fixTarget{}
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
		subject := fixSubject{byteSpan{a, z}, d.Code == "TFCK_REFERENCE"}
		fixes = append(fixes, fix{subject, d.Data.Suggestion})
		targets[subject] = fixTarget{}
	}
	if len(fixes) == 0 || ctx.Err() != nil {
		return result
	}
	findFixTargets(ctx, name, doc.text, targets)
	// Repeated findings can point at the same token. Don't choose between
	// competing replacements or return the same edit twice.
	byToken := map[byteSpan]string{}
	var order []byteSpan
	for _, f := range fixes {
		if ctx.Err() != nil {
			return result
		}
		t := targets[f.subject]
		r := t.bytes
		if r.start >= r.end || doc.text[r.start:r.end] == f.suggestion ||
			t.bare && f.suggestion == "for" || t.root && (f.suggestion == "true" || f.suggestion == "false" || f.suggestion == "null") {
			continue
		}
		if prev, ok := byToken[r]; !ok {
			byToken[r] = f.suggestion
			order = append(order, r)
		} else if prev != f.suggestion {
			byToken[r] = ""
		}
	}
	for _, r := range order {
		if suggestion := byToken[r]; suggestion != "" {
			edits := []object{{"range": doc.extent(r.start, r.end), "newText": suggestion}}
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

func findFixTargets(ctx context.Context, name, text string, targets map[fixSubject]fixTarget) {
	file, diags := hclsyntax.ParseConfig([]byte(text), name, hcl.InitialPos)
	if diags.HasErrors() || ctx.Err() != nil {
		return
	}
	bounds := func(r hcl.Range) byteSpan { return byteSpan{r.Start.Byte, r.End.Byte} }
	mark := func(subject fixSubject, t fixTarget) {
		if prev, ok := targets[subject]; ok && t.bytes.start >= subject.start && t.bytes.end <= subject.end {
			if prev != (fixTarget{}) && prev != t {
				t = fixTarget{bytes: byteSpan{-1, -1}}
			}
			targets[subject] = t
		}
	}
	exact := func(r byteSpan, t fixTarget) {
		mark(fixSubject{r, false}, t)
		mark(fixSubject{r, true}, t)
	}
	traversal := func(whole hcl.Range, steps hcl.Traversal, refStep int) {
		for i, step := range steps {
			s := bounds(step.SourceRange())
			switch a := step.(type) {
			case hcl.TraverseRoot:
				if text[s.start:s.end] == a.Name {
					exact(s, fixTarget{s, true, true})
				}
			case hcl.TraverseAttr:
				r := byteSpan{s.end - len(a.Name), s.end}
				if r.start < s.start || text[r.start:r.end] != a.Name {
					continue
				}
				t := fixTarget{bytes: r}
				exact(r, t)
				exact(s, t)
				if i == len(steps)-1 {
					mark(fixSubject{bounds(whole), false}, t)
				}
				if i == refStep {
					mark(fixSubject{bounds(whole), true}, t)
				}
			}
		}
	}
	_ = hclsyntax.VisitAll(file.Body.(*hclsyntax.Body), func(node hclsyntax.Node) hcl.Diagnostics {
		if ctx.Err() != nil {
			return nil
		}
		switch n := node.(type) {
		case *hclsyntax.Attribute:
			r := bounds(n.NameRange)
			if text[r.start:r.end] == n.Name {
				exact(r, fixTarget{bytes: r})
			}
		case *hclsyntax.ObjectConsKeyExpr:
			s := bounds(n.Range())
			r := s
			quoted := r.end-r.start >= 2 && text[r.start] == '"' && text[r.end-1] == '"'
			if quoted {
				r.start++
				r.end--
			}
			if !n.ForceNonLiteral && hclsyntax.ValidIdentifier(text[r.start:r.end]) {
				t := fixTarget{bytes: r, bare: !quoted}
				exact(s, t)
				exact(r, t)
			}
		case *hclsyntax.ScopeTraversalExpr:
			// TFCK_REFERENCE reports the missing declaration, not the final attribute.
			refStep := -1
			switch n.Traversal.RootName() {
			case "var", "local", "module":
				refStep = 1
			case "data":
				refStep = 2
			}
			traversal(n.Range(), n.Traversal, refStep)
		case *hclsyntax.RelativeTraversalExpr:
			traversal(n.Range(), n.Traversal, -1)
		}
		return nil
	})
}
