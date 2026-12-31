package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"

	"github.com/mkusaka/tfck/internal/lsp"
)

const queryUsage = `Usage
  tfck query 'SELECTOR' [DIR] [--refs] [--source] [--format text|json]
      Find declarations and blocks in every module below DIR (default .): position, docs, type, default
      --refs adds the places that refer to them, --source the text of the block
  tfck rename 'SELECTOR' NEW_NAME [DIR] [--write] [--format text|json]
      Rename the one match everywhere: references, callers, variable files and tests. Resources and
      module calls get a moved block
  tfck move OLD_PATH NEW_PATH [DIR] [--write] [--format text|json]
      Move a file or directory and update module sources and file paths

Selectors follow esquery
  variable#region                              a kind and a name
  aws_instance#web                             a resource type also is a kind
  resource[instance_type="t3.micro"]           = != ^= $= *= > >= < <= and /regex/ on arguments
  variable:not([description])                  :not() :has() :is() and :unused
  aws_security_group > ingress[from_port=22]   nested blocks; a space selects any depth
  [@module="modules/app"]                      also @file, @type, @name and @address
  modules/app/main.tf:12:9                     instead of a selector: the declaration of the name there
More: tfck docs query

Exit codes: query 0 found, 1 nothing found, 2 failure. rename and move 0 written or nothing to do, 1 previewed, 2 failure.`

func query(args []string, out, errOut io.Writer) int {
	fail := func(msg string) int { fmt.Fprintln(errOut, msg); return 2 }
	command := args[0]
	flags := map[string]bool{}
	format := "text"
	var rest []string
	for i := 1; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--help" || a == "-h":
			fmt.Fprintln(out, queryUsage)
			return 0
		case a == "--format" && i+1 < len(args):
			i++
			format = args[i]
		case strings.HasPrefix(a, "--format="):
			format = strings.TrimPrefix(a, "--format=")
		case command == "query" && (a == "--refs" || a == "--source"), command != "query" && a == "--write":
			flags[a] = true
		case strings.HasPrefix(a, "--"):
			return fail(queryUsage)
		default:
			rest = append(rest, a)
		}
	}
	required := 2
	if command == "query" {
		required = 1
	}
	if len(rest) < required || len(rest) > required+1 || format != "text" && format != "json" {
		return fail(queryUsage)
	}
	dir := "."
	if len(rest) > required {
		dir = rest[required]
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	encode := func(v any) error {
		enc := json.NewEncoder(out)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}
	var sel lsp.Query
	if command != "move" {
		var err error
		if sel, err = lsp.ParseQuery(rest[0]); err != nil {
			return fail(err.Error() + "\nSee tfck query --help")
		}
	}
	if command == "query" {
		found, err := lsp.Find(ctx, dir, sel, flags["--refs"], flags["--source"])
		if err != nil {
			return fail(err.Error())
		}
		if format == "json" {
			err = encode(found)
		} else {
			err = printSymbols(out, found)
		}
		if err != nil {
			return fail("Cannot print results")
		}
		if len(found) == 0 {
			return 1
		}
		return 0
	}
	var changes lsp.Changes
	var err error
	if command == "rename" {
		changes, err = lsp.RenameSymbol(ctx, dir, sel, rest[1])
	} else {
		changes, err = lsp.MovePath(ctx, dir, rest[0], rest[1])
	}
	if err != nil {
		return fail(err.Error())
	}
	if flags["--write"] {
		if err := changes.Write(); err != nil {
			return fail(err.Error())
		}
	}
	if format == "json" {
		err = encode(changes)
	} else {
		for _, e := range changes.Edits {
			if e.Old == "" {
				_, err = fmt.Fprintf(out, "%s add\n%s\n", e.Place, strings.Trim(e.New, "\n"))
			} else {
				_, err = fmt.Fprintf(out, "%s %s -> %s\n", e.Place, e.Old, e.New)
			}
			if err != nil {
				break
			}
		}
		if changes.From != "" && err == nil {
			_, err = fmt.Fprintf(out, "%s -> %s\n", changes.From, changes.To)
		}
	}
	if err != nil {
		return fail("Cannot print changes")
	}
	if !flags["--write"] && (len(changes.Edits) > 0 || changes.From != "") {
		return 1
	}
	return 0
}

func printSymbols(out io.Writer, found []lsp.Symbol) error {
	var b strings.Builder
	for _, s := range found {
		fmt.Fprintf(&b, "%s %s\n", s.Place, s.Address)
		line := func(name, text string) {
			if text != "" {
				fmt.Fprintf(&b, "  %s: %s\n", name, strings.ReplaceAll(text, "\n", "\n    "))
			}
		}
		line("docs", s.Docs)
		line("type", s.Type)
		line("default", s.Default)
		line("value", s.Value)
		line("url", s.URL)
		var refs []string
		for _, r := range s.References {
			refs = append(refs, r.String())
		}
		slices.Sort(refs)
		if len(refs) > 0 {
			line("references", "\n"+strings.Join(refs, "\n"))
		}
		line("source", s.Source)
	}
	_, err := io.WriteString(out, b.String())
	return err
}
