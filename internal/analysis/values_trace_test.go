package analysis

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

// A bound on a field of every element applies to each.value.field only if the
// projection keeps keys and the validations hold for every element.
func TestValuesElementBounds(t *testing.T) {
	catalog := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(catalog, []byte(`{"version":1,"resources":{"example":{"delay":[{"kind":"integer_range","min":0,"max":900}]}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	reg, err := provider.Load("", catalog)
	if err != nil {
		t.Fatal(err)
	}
	const all = "alltrue([for v in var.m : v.n <= 1200])"
	for _, tc := range []struct {
		name, condition, each, value string
		want                         bool
	}{
		{"all", all, "var.m", "each.value.n", true},
		{"values", "alltrue([for v in values(var.m) : v.n <= 1200])", "var.m", "each.value.n", true},
		{"alias", all, "local.alias", "each.value.n", true},
		{"renamed", all, "{ for k, v in var.m : k => { d = v.n } }", "each.value.d", true},
		{"same element", all, "{ for k, v in var.m : k => v }", "each.value.n", true},
		{"filtered", all, "{ for k, v in var.m : k => v if v.n < 10 }", "each.value.n", false},
		{"rekeyed", all, "{ for k, v in var.m : v.s => v }", "each.value.n", false},
		{"computed field", all, "{ for k, v in var.m : k => { n = v.n - 1000 } }", "each.value.n", false},
		{"other field", all, "var.m", "each.value.o", false},
		{"not a number", all, "var.m", "each.value.b", false},
		{"of a string", all, "var.m", "each.value.n.x", false},
		{"other collection", "alltrue([for v in var.other : v.n <= 1200])", "var.m", "each.value.n", false},
		{"filtered check", "alltrue([for v in var.m : v.n <= 1200 if v.b])", "var.m", "each.value.n", false},
		{"any", "anytrue([for v in var.m : v.n <= 1200])", "var.m", "each.value.n", false},
		{"not every", "!alltrue([for v in var.m : v.n <= 1200])", "var.m", "each.value.n", false},
		{"object check", "alltrue({ for k, v in var.m : k => v.n <= 1200 })", "var.m", "each.value.n", false},
		{"list check", "alltrue([var.m == {}])", "var.m", "each.value.n", false},
		{"unrelated check", "alltrue([for v in var.m : v.o <= 1200])", "var.m", "each.value.n", false},
	} {
		opt := snapshot(t, fmt.Sprintf(`
variable "m" {
  type = map(object({ n = number, o = number, b = bool, s = string }))
  validation {
    condition     = %s
    error_message = "x"
  }
}
variable "other" { type = map(object({ n = number })) }
locals { alias = var.m }
resource "example" "item" {
  for_each = %s
  delay    = %s
}
`, tc.condition, tc.each, tc.value))
		opt.Provider = reg
		got := valuesCodes(check(t, opt))
		if slices.Contains(got, "TFCK_RANGE") != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}
