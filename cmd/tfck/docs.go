package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/mkusaka/tfck"
	"github.com/mkusaka/tfck/internal/docsearch"
)

const docsUsage = `Usage
  tfck docs                    List the sections of the embedded documentation
  tfck docs ID                 Print a section and its subsections
  tfck docs search "QUERY"     Rank sections for an English query or a diagnostic code (JSON)
  tfck docs --json             List the sections as JSON
  tfck docs --all              Print every file`

var docsFiles = []string{"README.md", "docs/rules.md", "docs/nullability.md", "docs/query.md", "internal/lsp/README.md", "internal/provider/README.md"}

func docs(args []string, out, errOut io.Writer) int {
	fail := func(msg string) int { fmt.Fprintln(errOut, msg); return 2 }
	index, err := docsearch.Load(tfck.Docs, docsFiles...)
	if err != nil {
		return fail(err.Error())
	}
	printJSON := func(v any) error {
		enc := json.NewEncoder(out)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}
	switch {
	case len(args) == 0:
		for _, s := range index.Sections {
			line := strings.Repeat("  ", s.Depth) + s.ID + "  " + s.Title
			if s.Description != "" {
				line += " — " + s.Description
			}
			if _, err = fmt.Fprintln(out, line); err != nil {
				break
			}
		}
	case args[0] == "search" && len(args) == 2:
		err = printJSON(index.Search(args[1], 5))
	case len(args) > 1 || args[0] == "search":
		return fail(docsUsage)
	case args[0] == "--json":
		err = printJSON(index.Sections)
	case args[0] == "--all":
		_, err = io.WriteString(out, index.All())
	case strings.HasPrefix(args[0], "-"):
		return fail(docsUsage)
	default:
		section, ok := index.Lookup(args[0])
		if !ok {
			message := fmt.Sprintf("Unknown docs id %q", args[0])
			if ids := index.Suggest(args[0]); len(ids) > 0 {
				message += "\nNearest ids: " + strings.Join(ids, ", ")
			}
			return fail(message)
		}
		_, err = io.WriteString(out, section.Markdown)
	}
	if err != nil {
		return fail("Cannot print documentation")
	}
	return 0
}
