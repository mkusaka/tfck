package lsp

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// Argument is a completion candidate for the name of an argument or block.
type Argument struct {
	Name, Type      string
	Required, Block bool
	Values          []string // The only permitted ones.
	Limit, Default  string
	Replaces        bool // A change creates a new object.
}

func (a Argument) documentation() string {
	var lines []string
	add := func(name, text string) {
		if text != "" {
			lines = append(lines, name+text)
		}
	}
	add("values: ", strings.Join(a.Values, ", "))
	add("limit: ", a.Limit)
	add("default: ", a.Default)
	if a.Replaces {
		lines = append(lines, "A change replaces the object.")
	}
	return strings.Join(lines, "\n")
}

// Completer lists the arguments of a block in one module overlay. path names
// nested blocks. Without labels it lists the types of the kind. It can return
// nil when nothing is known.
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
		detail := a.Type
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
		if text := a.documentation(); text != "" {
			item["documentation"] = text
		}
		result = append(result, item)
	}
	return result
}

var (
	typePrefix  = regexp.MustCompile(`^\s*(resource|data|ephemeral)\s+"([A-Za-z0-9_-]*)$`)
	valuePrefix = regexp.MustCompile(`^\s*([A-Za-z_][A-Za-z0-9_-]*)\s*=\s*("?)([A-Za-z0-9_./:-]*)$`)
	blockTypes  = regexp.MustCompile(`^[a-z]*$`)
)

// complete returns what can follow at a position in a block: types, names and
// values. whole tells that nothing else can stand there.
func complete(doc *document, pos int, arguments func(text, kind string, labels, path []string) []Argument) (items []object, whole bool) {
	start := strings.LastIndexByte(doc.text[:pos], '\n') + 1
	line := doc.text[start:pos]
	end := len(doc.text)
	if n := strings.IndexByte(doc.text[pos:], '\n'); n >= 0 {
		end = pos + n
	}
	blank := doc.text[:start] + strings.Repeat(" ", end-start) + doc.text[end:]
	if m := typePrefix.FindStringSubmatch(line); m != nil {
		items = []object{}
		for _, a := range arguments(blank, m[1], nil, nil) {
			if strings.HasPrefix(a.Name, m[2]) {
				items = append(items, object{"label": a.Name, "kind": 7})
			}
		}
		return items, true
	}
	if m := valuePrefix.FindStringSubmatch(line); m != nil {
		site, ok := argumentAt(blank, start)
		if !ok {
			return nil, false
		}
		items = []object{}
		for _, a := range arguments(site.text, site.kind, site.labels, site.path) {
			if a.Name != m[1] {
				continue
			}
			values := a.Values
			if a.Type == "bool" && m[2] == "" {
				values = []string{"true", "false"}
			}
			for _, value := range values {
				if a.Type == "string" && m[2] == "" {
					value = strconv.Quote(value)
				}
				if strings.HasPrefix(value, m[3]) {
					items = append(items, object{"label": value, "kind": 12, "sortText": "0" + value})
				}
			}
		}
		return items, m[2] != ""
	}
	if site, ok := argumentAt(doc.text, pos); ok {
		if found := arguments(site.text, site.kind, site.labels, site.path); found != nil {
			return site.items(found), true
		}
		return nil, false
	}
	if partial := strings.TrimSpace(line); blockTypes.MatchString(partial) && strings.TrimSpace(doc.text[pos:end]) == "" && topLevel(blank, start) {
		items = []object{}
		for _, b := range append([]hcl.BlockHeaderSchema{{Type: "terraform"}}, headers.Blocks...) {
			if strings.HasPrefix(b.Type, partial) {
				items = append(items, object{"label": b.Type, "kind": 14})
			}
		}
		return items, true
	}
	return nil, false
}

func topLevel(text string, pos int) bool {
	f, _ := hclsyntax.ParseConfig([]byte(text), "", hcl.InitialPos)
	if f == nil {
		return false
	}
	return !slices.ContainsFunc(f.Body.(*hclsyntax.Body).Blocks, func(b *hclsyntax.Block) bool {
		return b.TypeRange.Start.Byte <= pos && pos < b.CloseBraceRange.End.Byte
	})
}
