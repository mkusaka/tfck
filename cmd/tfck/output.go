package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/fix"
	"github.com/mkusaka/tfck/internal/lsp"
	"github.com/mkusaka/tfck/internal/provider"
)

// jsonReport is what --format json prints.
type jsonReport struct {
	analysis.Report
	Matches []lsp.Hit  `json:"matches,omitempty"`
	Fixed   []fix.Edit `json:"fixed,omitempty"`
	full    bool       // List every place of a check that was not performed.
	excerpt bool       // Of a document, where --fix does not apply.
}

func printReport(out io.Writer, format string, r jsonReport) error {
	enc := json.NewEncoder(out)
	switch format {
	case "json":
		return enc.Encode(r)
	case "sarif":
		return enc.Encode(sarif(r.Report))
	case "github":
		if err := githubAnnotations(out, r.Report); err != nil {
			return err
		}
		_, err := fmt.Fprintf(out, "%d errors, %d deferred, %d suppressed\n", r.Errors, r.Deferred, len(r.Suppressed))
		return err
	}
	var head strings.Builder
	for _, e := range r.Fixed {
		fmt.Fprintf(&head, "%s:%d:%d fixed [%s] %s\n", e.File, e.Range.Line, e.Range.Column, e.Code, strings.ReplaceAll(e.Replacement, "\n", " "))
	}
	printHits(&head, r.Matches)
	if _, err := io.WriteString(out, head.String()); err != nil {
		return err
	}
	type reason struct{ code, message string }
	deferred := map[reason]int{}
	for _, d := range r.Diagnostics {
		if d.Severity == "deferred" {
			deferred[reason{d.Code, d.Message}]++
		}
	}
	repairable, risky := 0, 0
	printed := map[string]bool{} // Instances of a module share their findings.
	for _, d := range r.Diagnostics {
		var b strings.Builder
		fmt.Fprintf(&b, "%s:%d:%d %s [%s] %s", d.Range.File, d.Range.Line, d.Range.Column, d.Severity, d.Code, d.Message)
		if why := (reason{d.Code, d.Message}); d.Severity == "deferred" && !r.full {
			n := deferred[why]
			if n == 0 {
				continue
			}
			if deferred[why] = 0; n > 1 {
				fmt.Fprintf(&b, " (and %d more, see --level info)", n-1)
			}
		}
		b.WriteByte('\n')
		for _, extra := range detailLines(d) {
			fmt.Fprintln(&b, " ", extra)
		}
		if printed[b.String()] {
			continue
		}
		printed[b.String()] = true
		if _, err := fmt.Fprint(out, b.String()); err != nil {
			return err
		}
		if fix.Repairable(d, false) {
			repairable++
		} else if fix.Repairable(d, true) {
			risky++
		}
	}
	hint := ""
	if r.excerpt {
		repairable, risky = 0, 0
	}
	if repairable > 0 && len(r.Fixed) == 0 {
		hint = fmt.Sprintf(". Try tfck --fix --dry-run for %d of them", repairable)
	} else if risky > 0 {
		hint = fmt.Sprintf(". Try tfck --fix --unsafe --dry-run for %d of them, and review the changes", risky)
	}
	_, err := fmt.Fprintf(out, "%d errors, %d deferred, %d suppressed%s\n", r.Errors, r.Deferred, len(r.Suppressed), hint)
	return err
}

type obj = map[string]any

func sarif(r analysis.Report) obj {
	results := []obj{}
	add := func(d analysis.Diagnostic, inSource bool) {
		level := d.Severity
		if level == "deferred" || level == "info" {
			level = "note"
		}
		loc := d.Range
		location := obj{"artifactLocation": obj{"uri": (&url.URL{Path: loc.File}).EscapedPath()}, "region": obj{"startLine": loc.Line, "startColumn": loc.Column}}
		result := obj{"ruleId": d.Code, "level": level, "message": obj{"text": d.Message}, "locations": []obj{{"physicalLocation": location}}, "partialFingerprints": obj{"tfck/v1": d.ID}}
		if d.Details != (provider.Details{}) {
			result["properties"] = d.Details
		}
		if inSource {
			result["suppressions"] = []obj{{"kind": "inSource"}}
		}
		results = append(results, result)
	}
	for _, d := range r.Diagnostics {
		add(d, false)
	}
	for _, d := range r.InSource {
		add(d, true)
	}
	return obj{"version": "2.1.0", "runs": []obj{{"tool": obj{"driver": obj{"name": "tfck", "version": version}}, "columnKind": "unicodeCodePoints", "results": results}}}
}

// githubAnnotations prints workflow commands that annotate a pull request.
// GitHub resolves files against the repository, and names are relative to the
// working directory. Deferred checks are only counted.
func githubAnnotations(out io.Writer, r analysis.Report) error {
	data := strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A")
	property := strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A", ":", "%3A", ",", "%2C")
	printed := map[string]bool{} // Instances of a module share their findings.
	for _, d := range r.Diagnostics {
		if d.Severity == "deferred" {
			continue
		}
		level := d.Severity
		if level == "info" {
			level = "notice"
		}
		var text strings.Builder
		text.WriteString(d.Message)
		for _, extra := range detailLines(d) {
			text.WriteString("\n" + extra)
		}
		// A column range is only valid on one line.
		columns := ""
		if d.Range.Line == d.Range.EndLine {
			columns = fmt.Sprintf(",col=%d,endColumn=%d", d.Range.Column, d.Range.EndColumn)
		}
		line := fmt.Sprintf("::%s file=%s,line=%d,endLine=%d%s,title=%s::%s\n", level, property.Replace(d.Range.File),
			d.Range.Line, d.Range.EndLine, columns, property.Replace(d.Code), data.Replace(text.String()))
		if printed[line] {
			continue
		}
		printed[line] = true
		if _, err := fmt.Fprint(out, line); err != nil {
			return err
		}
	}
	return nil
}

func detailLines(d analysis.Diagnostic) []string {
	var lines []string
	for _, extra := range [][2]string{{"expected", d.Expected}, {"actual", d.Actual}, {"suggestion", d.Suggestion}, {"provider", d.ProviderMessage}} {
		if extra[1] != "" {
			lines = append(lines, extra[0]+": "+extra[1])
		}
	}
	return lines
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

func printHits(b *strings.Builder, found []lsp.Hit) {
	for _, h := range found {
		at := fmt.Sprintf("%s:%d:%d", h.File, h.Range.Start.Line+1, h.Range.Start.Column+1)
		indent := "  "
		if !h.Declares {
			text := h.Text
			if first, _, more := strings.Cut(text, "\n"); more {
				text = strings.TrimRight(first, "\r") + " ..."
			}
			fmt.Fprintf(b, "%s info %s\n", at, text)
			if h.In != "" {
				fmt.Fprintf(b, "  in: %s\n", h.In)
			}
			indent = "    "
		}
		for _, s := range h.Symbols {
			if h.Declares {
				fmt.Fprintf(b, "%s info %s\n", s.Place, s.Address)
			} else {
				fmt.Fprintf(b, "  %s %s\n", s.Address, s.Place)
			}
			line := func(name, text string) {
				if text != "" {
					fmt.Fprintf(b, "%s%s: %s\n", indent, name, strings.ReplaceAll(text, "\n", "\n"+indent+"  "))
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
			line("references", strings.Join(refs, "\n"))
		}
	}
}
