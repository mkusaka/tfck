package provider_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/provider"
)

// Only errors that need the schema of a provider outside the lockfile become
// warnings.
func TestAssumedSchemaErrors(t *testing.T) {
	t.Setenv("TFCK_CACHE_DIR", t.TempDir())
	const locked, assumed = "registry.terraform.io/hashicorp/locked", "registry.terraform.io/hashicorp/other"
	hash := provider.CacheTestSchema(t, locked, "1.0.0", "locked_item", "name")
	provider.CacheTestSchema(t, assumed, "2.0.0", "other_item", "name")
	root := t.TempDir()
	for name, text := range map[string]string{
		".terraform.lock.hcl": "provider \"" + locked + "\" {\n  version = \"1.0.0\"\n  hashes  = [\"" + hash + "\"]\n}\n",
		"main.tf": `resource "locked_item" "a" { nam = "x" }
resource "other_item" "a" { nam = "x" }
resource "other_item" "b" {
  lifecycle { ignore_changes = [nam] }
}
resource "terraform_data" "a" {}
output "a" { value = terraform_data.a.idd }
output "b" { value = other_item.a.idd }
`,
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reg, err := provider.Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	view, done := reg.WithCachedSchemas(t.Context(), root)
	defer done()
	report, err := analysis.Analyze(t.Context(), analysis.Options{Root: root, Provider: view})
	if err != nil {
		t.Fatal(err)
	}
	lines := map[string][]int{}
	for _, d := range report.Diagnostics {
		if d.Severity == "error" || strings.Contains(d.Message, "going by other 2.0.0") {
			lines[d.Severity] = append(lines[d.Severity], d.Range.Line)
		}
	}
	if !slices.Equal(lines["error"], []int{1, 7}) || !slices.Equal(lines["warning"], []int{2, 4, 8}) || report.Errors != 2 {
		t.Errorf("%v, %d errors", lines, report.Errors)
	}
}
