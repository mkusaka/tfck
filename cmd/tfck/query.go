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
	"github.com/mkusaka/tfck/internal/pattern"
	"github.com/mkusaka/tfck/internal/selector"
)

const queryUsage = `Usage
  tfck query  -p PATTERN | -k SELECTOR | FILE:LINE[:COL]  [DIR] [-r TEMPLATE [-U]] [--refs] [--source] [--json]
      Find code in every module below DIR (default .). Declarations come with position, docs, type and default
      --refs adds the places that refer to them, --source the text. -r rewrites the matches of a pattern
  tfck rename -p PATTERN | -k SELECTOR | FILE:LINE[:COL]  -r NEW_NAME [DIR] [-U] [--json]
      Rename declarations everywhere: references, callers, variable files and tests. Resources and
      module calls get a moved block
  tfck delete -p PATTERN | -k SELECTOR | FILE:LINE[:COL]  [DIR] [-U] [--json]
      Remove blocks and arguments, unless something still refers to them
  tfck move OLD_PATH NEW_PATH [DIR] [-U] [--json]
      Move a file or directory and update module sources and file paths
  Changes are printed. -U (--update-all) applies them.

Patterns are those of ast-grep: $X is one node, $$$ any number, $_ is not captured
  -p 'instance_type = $TYPE'
  -p 'resource "aws_instance" $NAME { $$$ instance_type = "t3.micro" $$$ }'
  -p 'variable $N { $$$ }' -r 'app_$N'         with rename
  -p 'lookup($M, $K)' -r '$M[$K]' -U           with query
  --strictness relaxed                         match nothing that the pattern leaves out

Selectors follow esquery
  -k 'variable#region'                         a kind and a name
  -k 'aws_instance[instance_type="t3.micro"]'  = != ^= $= *= > >= < <= and /regex/ on arguments
  -k '*:unused'                                also :not() :has() :is()
  -k 'aws_security_group > ingress'            nested blocks; a space selects any depth
  -k '[@module="modules/app"]'                 also @file, @type, @name and @address
More: tfck docs query

Exit codes: query 0 found, 1 nothing found, 2 failure. Changes 0 written or nothing to do, 1 previewed, 2 failure.`

func query(args []string, out, errOut io.Writer) int {
	fail := func(msg string) int { fmt.Fprintln(errOut, msg); return 2 }
	command := args[0]
	flags, values := map[string]bool{}, map[string]string{}
	long := map[string]string{"--pattern": "-p", "--kind": "-k", "--rewrite": "-r", "--update-all": "-U"}
	var rest []string
	for i := 1; i < len(args); i++ {
		name, value, inline := strings.Cut(args[i], "=")
		if !strings.HasPrefix(name, "--") {
			name, inline = args[i], false
		}
		if short := long[name]; short != "" {
			name = short
		}
		switch {
		case name == "--help" || name == "-h":
			fmt.Fprintln(out, queryUsage)
			return 0
		case name == "--json":
			values[name] = "pretty"
			if inline {
				values[name] = value
			}
		case command != "move" && (name == "-p" || name == "-k" || name == "--strictness"), (command == "query" || command == "rename") && name == "-r":
			if !inline {
				if i++; i == len(args) {
					return fail(name + " needs a value\nSee tfck query --help")
				}
				value = args[i]
			}
			if _, twice := values[name]; twice {
				return fail(name + " is given twice")
			}
			values[name] = value
		case !inline && (name == "-U" || command == "query" && (name == "--refs" || name == "--source")):
			flags[name] = true
		case strings.HasPrefix(name, "-"):
			return fail(queryUsage)
		default:
			rest = append(rest, args[i])
		}
	}
	style, asJSON := values["--json"]
	if asJSON && !slices.Contains([]string{"pretty", "compact", "stream"}, style) {
		return fail("--json accepts pretty, compact or stream")
	}
	rewrite, rewrites := values["-r"]
	selected := lsp.Query{}
	from, to := "", ""
	if command == "move" {
		if len(rest) < 2 {
			return fail(queryUsage)
		}
		from, to, rest = rest[0], rest[1], rest[2:]
	} else {
		text, hasPattern := values["-p"]
		selection, hasSelector := values["-k"]
		var err error
		switch {
		case hasPattern && hasSelector:
			return fail("use either -p or -k")
		case hasPattern:
			selected.Pattern, err = pattern.Parse(text)
		case hasSelector:
			selected.Selector, err = selector.Parse(selection)
		default:
			ok := false
			if len(rest) > 0 {
				selected, ok = lsp.ParsePosition(rest[0])
			}
			if !ok {
				return fail("give a pattern with -p, a selector with -k, or FILE:LINE[:COLUMN]\nSee tfck query --help")
			}
			rest = rest[1:]
		}
		if err != nil {
			return fail(err.Error() + "\nSee tfck query --help")
		}
		if strictness, ok := values["--strictness"]; ok {
			if !hasPattern || strictness != "smart" && strictness != "relaxed" {
				return fail("--strictness accepts smart or relaxed, with -p")
			}
			selected.Pattern.Exact = strictness == "relaxed"
		}
		if command == "query" && rewrites && !hasPattern {
			return fail("tfck query rewrites the matches of a pattern. Use tfck rename to change names")
		}
		if command == "rename" && !rewrites {
			return fail("give the new name with -r")
		}
	}
	if len(rest) > 1 || command == "query" && !rewrites && flags["-U"] {
		return fail(queryUsage)
	}
	dir := "."
	if len(rest) == 1 {
		dir = rest[0]
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	encoder := json.NewEncoder(out)
	encoder.SetEscapeHTML(false)
	if style == "pretty" {
		encoder.SetIndent("", "  ")
	}
	if command == "query" && !rewrites {
		found, err := lsp.Find(ctx, dir, selected, flags["--refs"], flags["--source"])
		if err != nil {
			return fail(err.Error())
		}
		switch {
		case style == "stream":
			for _, h := range found {
				if err == nil {
					err = encoder.Encode(h)
				}
			}
		case asJSON:
			err = encoder.Encode(found)
		default:
			err = printHits(out, found, flags["--source"])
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
	switch command {
	case "query":
		changes, err = lsp.Rewrite(ctx, dir, selected, rewrite)
	case "rename":
		changes, err = lsp.Rename(ctx, dir, selected, rewrite)
	case "delete":
		changes, err = lsp.Delete(ctx, dir, selected)
	default:
		changes, err = lsp.MovePath(ctx, dir, from, to)
	}
	if err != nil {
		return fail(err.Error())
	}
	if flags["-U"] {
		if err := changes.Write(); err != nil {
			return fail(err.Error())
		}
	}
	if asJSON {
		err = encoder.Encode(changes)
	} else {
		err = printChanges(out, changes)
	}
	if err != nil {
		return fail("Cannot print changes")
	}
	if n := len(changes.Skipped); n > 0 {
		fmt.Fprintf(errOut, "%d left alone, since the pattern does not mention everything in them (add $$$), such as %s\n", n, changes.Skipped[0])
	}
	if !flags["-U"] && (len(changes.Edits) > 0 || changes.From != "") {
		return 1
	}
	return 0
}

func printChanges(out io.Writer, changes lsp.Changes) error {
	var b strings.Builder
	for _, e := range changes.Edits {
		old, text := strings.Trim(e.Old, "\r\n"), strings.Trim(e.New, "\r\n")
		switch {
		case e.Old == "":
			fmt.Fprintf(&b, "%s add\n%s\n", e.Place, text)
		case e.New == "":
			fmt.Fprintf(&b, "%s delete\n%s\n", e.Place, old)
		case strings.Contains(old+text, "\n"):
			fmt.Fprintf(&b, "%s\n- %s\n+ %s\n", e.Place, strings.ReplaceAll(old, "\n", "\n- "), strings.ReplaceAll(text, "\n", "\n+ "))
		default:
			fmt.Fprintf(&b, "%s %s -> %s\n", e.Place, old, text)
		}
	}
	if changes.From != "" {
		fmt.Fprintf(&b, "%s -> %s\n", changes.From, changes.To)
	}
	_, err := io.WriteString(out, b.String())
	return err
}

func printHits(out io.Writer, found []lsp.Hit, source bool) error {
	var b strings.Builder
	for _, h := range found {
		if h.Symbol == nil {
			text := h.Text
			if first, _, more := strings.Cut(text, "\n"); more && !source {
				text = strings.TrimRight(first, "\r") + " ..."
			}
			fmt.Fprintf(&b, "%s:%d:%d %s\n", h.File, h.Range.Start.Line+1, h.Range.Start.Column+1, text)
			if h.In != "" {
				fmt.Fprintf(&b, "  in: %s\n", h.In)
			}
			continue
		}
		s := h.Symbol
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
