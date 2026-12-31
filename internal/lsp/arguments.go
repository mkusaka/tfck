package lsp

import (
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// Argument is a completion candidate for the name of an argument or block.
type Argument struct {
	Name, Detail    string
	Required, Block bool
}

// Completer lists the arguments of a block in one module overlay. path names
// nested blocks. It can return nil when nothing is known.
type Completer func(root string, files map[string][]byte, kind string, labels, path []string) []Argument

type argumentSite struct {
	kind         string
	labels, path []string
	present      map[string]bool // arguments that are already set
	partial      string
	text         string // source without the incomplete name, so that it parses
}

// argumentAt recognizes a name at the start of a line inside a block.
func argumentAt(text string, pos int) (argumentSite, bool) {
	start := strings.LastIndexByte(text[:pos], '\n') + 1
	partial := strings.TrimLeft(text[start:pos], " \t")
	if strings.IndexFunc(partial, separator) >= 0 || strings.Contains(partial, ".") {
		return argumentSite{}, false
	}
	end := pos + len(text[pos:]) - len(strings.TrimLeftFunc(text[pos:], func(r rune) bool { return !separator(r) }))
	if rest, _, _ := strings.Cut(text[end:], "\n"); strings.TrimSpace(rest) != "" {
		return argumentSite{}, false // The name of an existing argument.
	}
	from := pos - len(partial)
	site := argumentSite{partial: partial, text: text[:from] + strings.Repeat(" ", end-from) + text[end:]}
	f, _ := hclsyntax.ParseConfig([]byte(site.text), "", hcl.InitialPos)
	if f == nil {
		return argumentSite{}, false
	}
	body, ok := f.Body.(*hclsyntax.Body)
	if !ok {
		return argumentSite{}, false
	}
	for depth := 0; ; depth++ {
		for _, a := range body.Attributes {
			if a.SrcRange.Start.Byte <= from && from < a.SrcRange.End.Byte {
				return argumentSite{}, false // Inside an object or a heredoc.
			}
		}
		var inner *hclsyntax.Block
		for _, b := range body.Blocks {
			if b.OpenBraceRange.End.Byte <= from && from <= b.CloseBraceRange.Start.Byte {
				inner = b
			}
		}
		if inner == nil {
			site.present = map[string]bool{}
			for name := range body.Attributes {
				site.present[name] = true
			}
			return site, depth > 0
		}
		body = inner.Body
		switch {
		case depth == 0:
			site.kind, site.labels = inner.Type, inner.Labels
		case inner.Type == "dynamic" && len(inner.Labels) == 1:
			site.path = append(site.path, inner.Labels[0], "")
		case inner.Type == "content" && len(site.path) > 0 && site.path[len(site.path)-1] == "":
			site.path = site.path[:len(site.path)-1]
		default:
			site.path = append(site.path, inner.Type)
		}
	}
}

func (site argumentSite) items(arguments []Argument) []object {
	result := []object{}
	for _, a := range arguments {
		if site.present[a.Name] || !strings.HasPrefix(a.Name, site.partial) {
			continue
		}
		detail := a.Detail
		kind := 10 // Property
		if a.Block {
			detail, kind = "block", 7 // Class
		}
		order := "1"
		if a.Required {
			detail, order = strings.TrimSpace("required "+detail), "0"
		}
		item := object{"label": a.Name, "kind": kind, "sortText": order + a.Name}
		if detail != "" {
			item["detail"] = detail
		}
		result = append(result, item)
	}
	return result
}
