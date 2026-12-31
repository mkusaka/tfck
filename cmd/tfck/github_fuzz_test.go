package main

import (
	"bytes"
	"net/url"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/provider"
)

// Text from a module or a provider must not add a workflow command or change
// the properties of its own.
func FuzzGitHubAnnotations(f *testing.F) {
	f.Add("main.tf", "message", "expected", "provider")
	f.Add("a,b:c/%0A.tf", "x\n::error::y", "%", "\r\n::add-mask::z")
	f.Fuzz(func(t *testing.T, file, message, expected, fromProvider string) {
		d := analysis.Diagnostic{Code: "TFCK_TEST", Severity: "warning", Message: message, Range: analysis.Location{File: file, Line: 1, Column: 2, EndLine: 1, EndColumn: 3},
			Details: provider.Details{Expected: expected, ProviderMessage: fromProvider}}
		var out bytes.Buffer
		if err := githubAnnotations(&out, ".", analysis.Report{Diagnostics: []analysis.Diagnostic{d}}); err != nil {
			t.Fatal(err)
		}
		line, rest, ok := strings.Cut(out.String(), "\n")
		if !ok || rest != "" || strings.Contains(line, "\r") {
			t.Fatalf("not a single line: %q", out.String())
		}
		properties, text, ok := strings.Cut(strings.TrimPrefix(line, "::warning "), "::")
		if !ok || strings.Count(properties, ",") != 5 || !strings.HasSuffix(properties, ",line=1,endLine=1,col=2,endColumn=3,title=TFCK_TEST") {
			t.Fatalf("unexpected properties: %q", properties)
		}
		want := message
		if expected != "" {
			want += "\nexpected: " + expected
		}
		if fromProvider != "" {
			want += "\nprovider: " + fromProvider
		}
		got, err := url.PathUnescape(text)
		if err != nil || got != want {
			t.Fatalf("got %q, want %q (%v)", got, want, err)
		}
	})
}
