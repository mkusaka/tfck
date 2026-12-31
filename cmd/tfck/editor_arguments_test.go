package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/provider"
)

func editorOptions(t *testing.T) analysis.Options {
	t.Helper()
	reg, err := provider.Load("../../internal/provider/testdata/aws-schema.json", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reg.Close)
	return analysis.Options{Provider: reg}
}

func TestEditorArguments(t *testing.T) {
	files := map[string][]byte{
		"main.tf":       []byte("resource \"aws_sqs_queue\" \"q\" {\n}\nmodule \"m\" {\n  source = \"./child\"\n}\n"),
		"child/main.tf": []byte("variable \"size\" { type = number }\nvariable \"tags\" {\n  type    = map(string)\n  default = {}\n}\n"),
	}
	root := t.TempDir()
	complete := editorArguments(t.Context(), editorOptions(t))
	find := func(kind string, labels []string, name string) string {
		for _, a := range complete(root, maps.Clone(files), kind, labels, nil) {
			if a.Name == name {
				if a.Required {
					return "required " + a.Detail
				}
				return "optional " + a.Detail
			}
		}
		return ""
	}
	queue, module := []string{"aws_sqs_queue", "q"}, []string{"m"}
	for _, tc := range []struct{ got, want string }{
		{find("resource", queue, "delay_seconds"), "optional number"},
		{find("resource", queue, "for_each"), "optional "},
		{find("module", module, "size"), "required number"},
		{find("module", module, "tags"), "optional map(string)"},
		{find("module", []string{"gone"}, "size"), ""},
	} {
		if tc.got != tc.want {
			t.Errorf("got %q, want %q", tc.got, tc.want)
		}
	}
}

func TestEditorCases(t *testing.T) {
	root := t.TempDir()
	files := map[string][]byte{"main.tf": []byte("variable \"on\" { type = bool }\noutput \"o\" { value = [for x in [var.on] : x if x][0] }\n")}
	if err := os.WriteFile(filepath.Join(root, "main.tf"), files["main.tf"], 0o600); err != nil {
		t.Fatal(err)
	}
	analyze, stop := editorCases(editorOptions(t))(t.Context(), nil)
	defer stop()
	ds := analyze(t.Context(), root, files)
	if len(ds) != 1 || !strings.Contains(ds[0].Message, "when var.on is false") {
		t.Fatalf("%+v", ds)
	}
}

func TestFixLengthComparison(t *testing.T) {
	root := t.TempDir()
	const source = `variable "names" { type = list(string) }
variable "tags" { type = map(string) }
variable "one" { type = string }
output "a" { value = var.names == [] ? 1 : 2 }
output "b" { value = {} != var.tags }
output "c" { value = var.names == ["a"] }
`
	path := filepath.Join(root, "main.tf")
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut strings.Builder
	if code := run([]string{"fix", root, "--write", "--unsafe"}, &out, &errOut); code != 0 {
		t.Fatal(code, out.String(), errOut.String())
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(got), "\n")
	want := []string{`output "a" { value = length(var.names) == 0 ? 1 : 2 }`, `output "b" { value = 0 != length(var.tags) }`, `output "c" { value = var.names == ["a"] }`}
	if !slices.Equal(lines[3:6], want) {
		t.Fatalf("%s\n%s", got, errOut.String())
	}
}
