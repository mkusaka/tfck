package main

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/mkusaka/tfck/internal/analysis"
)

// githubAnnotations prints workflow commands that annotate a pull request.
// GitHub resolves files against the repository, so names become relative to
// the working directory. Deferred checks are only counted.
func githubAnnotations(out io.Writer, root string, r analysis.Report) error {
	data := strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A")
	property := strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A", ":", "%3A", ",", "%2C")
	name := func(file string) string {
		path := filepath.Join(root, filepath.FromSlash(file))
		if abs, err := filepath.Abs(path); err == nil {
			if cwd, err := filepath.Abs("."); err == nil {
				if rel, err := filepath.Rel(cwd, abs); err == nil {
					path = rel
				}
			}
		}
		return filepath.ToSlash(path)
	}
	for _, d := range r.Diagnostics {
		if d.Severity == "deferred" {
			continue
		}
		text := d.Message
		for _, extra := range detailLines(d) {
			text += "\n" + extra
		}
		// A column range is only valid on one line.
		columns := ""
		if d.Range.Line == d.Range.EndLine {
			columns = fmt.Sprintf(",col=%d,endColumn=%d", d.Range.Column, d.Range.EndColumn)
		}
		if _, err := fmt.Fprintf(out, "::%s file=%s,line=%d,endLine=%d%s,title=%s::%s\n", d.Severity, property.Replace(name(d.Range.File)),
			d.Range.Line, d.Range.EndLine, columns, property.Replace(d.Code), data.Replace(text)); err != nil {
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
