package analysis

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

// languageCase is a configuration with the complete list of findings that it
// must give, as "CODE line message -> suggestion [expected]". Deferred checks are left out.
type languageCase struct {
	name, source string
	want         []string
}

func languageFindings(r Report) []string {
	var out []string
	for _, d := range r.Diagnostics {
		if d.Severity == "deferred" {
			continue
		}
		line := fmt.Sprintf("%s %d %s", d.Code, d.Range.Line, d.Message)
		if d.Suggestion != "" {
			line += " -> " + d.Suggestion
		}
		if d.Expected != "" {
			line += " [" + d.Expected + "]"
		}
		if d.Range.File != "main.tf" {
			line = d.Range.File + " " + line
		}
		out = append(out, line)
	}
	slices.Sort(out)
	return out
}

func languageTree(t testing.TB, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

type languageLayout struct {
	name  string
	files map[string]string
	want  []string
}

func languageLayouts(t *testing.T, cases []languageLayout) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			languageCompare(t, check(t, Options{Root: languageTree(t, tc.files), Cases: true}), tc.want)
		})
	}
}

// languageSchemaLayouts is languageLayouts with the provider of
// testdata/language_schema.json and, optionally, rule levels.
func languageSchemaLayouts(t *testing.T, rules map[string]string, cases []languageLayout) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reg, err := provider.Load("testdata/language_schema.json", "")
			if err != nil {
				t.Fatal(err)
			}
			languageCompare(t, check(t, Options{Root: languageTree(t, tc.files), Provider: reg, Rules: rules, Cases: true}), tc.want)
		})
	}
}

func languageCompare(t testing.TB, r Report, findings []string) {
	t.Helper()
	got, want := languageFindings(r), slices.Sorted(slices.Values(findings))
	if !slices.Equal(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func languageTable(t *testing.T, cases []languageCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"main.tf": tc.source}
			if text, ok := strings.CutPrefix(tc.source, "JSON"); ok {
				files = map[string]string{"main.tf.json": text}
			}
			files["child/main.tf"] = "variable \"enable\" { default = false }\n"
			languageCompare(t, check(t, Options{Root: languageTree(t, files)}), tc.want)
		})
	}
}
