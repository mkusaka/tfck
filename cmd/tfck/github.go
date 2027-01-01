package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/mkusaka/tfck/internal/analysis"
)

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
