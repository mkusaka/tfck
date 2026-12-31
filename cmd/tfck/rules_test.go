package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/analysis"
)

func TestRuleLevels(t *testing.T) {
	repo := t.TempDir()
	root := filepath.Join(repo, "envs", "prod")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	main := filepath.Join(root, "main.tf")
	source := `variable "item" { type = object({ name = string }) }
variable "n" { type = number }
output "warning" { value = try(1) }
output "error" { value = var.item.nmae }
resource "terraform_data" "deferred" { count = var.n }
`
	write(main, source)
	config := filepath.Join(repo, ".tfck.hcl")
	diagnose := func(args ...string) (int, map[string]string, analysis.Report, string) {
		t.Helper()
		var out, stderr bytes.Buffer
		exit := runIn(append([]string{root, "--format", "json"}, args...), &out, &stderr)
		var r analysis.Report
		if exit != 2 && json.Unmarshal(out.Bytes(), &r) != nil {
			t.Fatal(out.String(), stderr.String())
		}
		got := map[string]string{}
		for _, d := range r.Diagnostics {
			got[d.Code] = d.Severity
		}
		return exit, got, r, stderr.String()
	}
	_, _, before, _ := diagnose()
	for _, tc := range []struct {
		name, rules              string
		exit, hidden, errors     int
		try, expression, counted string
	}{
		{"none", "", 1, 0, 1, "warning", "error", "deferred"},
		{"off", `TFCK_EXPRESSION = "off"`, 0, 1, 0, "warning", "", "deferred"},
		{"warn", `TFCK_EXPRESSION = "warn"`, 0, 0, 0, "warning", "warning", "deferred"},
		{"error", `TFCK_TRY = "error"`, 1, 0, 2, "error", "error", "deferred"},
		{"unperformed check keeps its level", `TFCK_COUNT = "error"`, 1, 0, 1, "warning", "error", "deferred"},
		{"unperformed check off", `TFCK_COUNT = "off"`, 1, 1, 1, "warning", "error", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(config, "rules {\n"+tc.rules+"\n}\n")
			exit, got, r, _ := diagnose()
			if exit != tc.exit || len(r.Suppressed) != tc.hidden || r.Errors != tc.errors || got["TFCK_TRY"] != tc.try || got["TFCK_EXPRESSION"] != tc.expression || got["TFCK_COUNT"] != tc.counted {
				t.Fatal(exit, got, r)
			}
			for _, d := range r.Diagnostics {
				same := false
				for _, old := range before.Diagnostics {
					same = same || old.ID == d.ID
				}
				if !same {
					t.Fatal("a level changed a diagnostic ID", d)
				}
			}
		})
	}
	t.Run("fix", func(t *testing.T) {
		for level, edits := range map[string]bool{"off": false, "warn": true} {
			write(config, `rules { TFCK_EXPRESSION = "`+level+`" }`)
			var out, stderr bytes.Buffer
			runIn([]string{root, "--fix", "--dry-run"}, &out, &stderr)
			if strings.Contains(out.String(), "+output \"error\" { value = var.item.name }") != edits {
				t.Fatal(level, out.String(), stderr.String())
			}
		}
	})
	t.Run("syntax errors stay", func(t *testing.T) {
		write(config, `rules { TFCK_EXPRESSION = "off" }`)
		write(main, "output {")
		if exit, _, r, _ := diagnose(); exit != 1 || r.Errors == 0 {
			t.Fatal(exit, r)
		}
		write(main, source)
	})
	t.Run("nearest file within the repository", func(t *testing.T) {
		write(config, `rules { TFCK_EXPRESSION = "off" }`)
		near := filepath.Join(root, ".tfck.hcl")
		write(near, "rules {}\n")
		if exit, _, _, _ := diagnose(); exit != 1 {
			t.Fatal("a parent file overrides the nearest one")
		}
		if err := os.Remove(near); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
			t.Fatal(err)
		}
		if exit, _, _, _ := diagnose(); exit != 1 {
			t.Fatal("a file outside the repository applies")
		}
		if err := os.Remove(filepath.Join(root, ".git")); err != nil {
			t.Fatal(err)
		}
	})
	for text, want := range map[string]string{
		`rules { TFCK_TYPO = "off" }`:                                 ".tfck.hcl:1: unknown rule TFCK_TYPO",
		`rules { TFCK_EVAL = "off" }`:                                 "unknown rule TFCK_EVAL",
		`rules { TFCK_TRY = "warning" }`:                              `TFCK_TRY must be "off", "warn" or "error"`,
		"rules { TFCK_TRY = \"off\" }\nrules { TFCK_TRY = \"warn\" }": ".tfck.hcl:2: duplicate rule TFCK_TRY",
		"rule {}": "Unsupported block type",
		"rules {": ".tfck.hcl:1: ",
	} {
		write(config, text)
		if exit, _, _, stderr := diagnose(); exit != 2 || !strings.Contains(stderr, want) {
			t.Errorf("%q: exit %d, stderr %q", text, exit, stderr)
		}
	}
	t.Run("editor", func(t *testing.T) {
		files := map[string][]byte{"main.tf": []byte(source)}
		codes := func() map[string]string {
			got := map[string]string{}
			for _, d := range editorDiagnostics(t.Context(), analysis.Options{}, root, files) {
				got[d.Code] = d.Severity
			}
			return got
		}
		if got := codes(); got["TFCK_CONFIG"] != "warning" || got["TFCK_EXPRESSION"] != "error" {
			t.Fatal(got)
		}
		write(config, `rules { TFCK_EXPRESSION = "warn" }`)
		if got := codes(); got["TFCK_CONFIG"] != "" || got["TFCK_EXPRESSION"] != "warning" {
			t.Fatal(got)
		}
	})
}
