package analysis

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

func TestValuesValidationAgainstCatalog(t *testing.T) {
	catalog := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(catalog, []byte(`{"version":1,"resources":{"example":{"delay":[{"kind":"integer_range","min":0,"max":900}]}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	reg, err := provider.Load("", catalog)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, variable, value string
		want                  bool
	}{
		{"one value", "type = number\n validation {\n condition = var.x == 901\n error_message = \"x\"\n }", "var.x", true},
		{"sensitive", "type = number\n sensitive = true\n validation {\n condition = var.x == 901\n error_message = \"x\"\n }", "var.x", false},
		{"ephemeral", "type = number\n ephemeral = true\n validation {\n condition = var.x == 901\n error_message = \"x\"\n }", "var.x", false},
		{"no validation", "type = number", "var.x", false},
		{"validation without condition", "type = number\n validation {\n error_message = \"x\"\n }", "var.x", false},
		{"any type", "type = any\n validation {\n condition = var.x == 901\n error_message = \"x\"\n }", "var.x", false},
		{"other value", "type = number\n validation {\n condition = var.x == 901\n error_message = \"x\"\n }", "var.x + 0", false},
	} {
		opt := snapshot(t, fmt.Sprintf("variable \"x\" {\n %s\n}\nresource \"example\" \"item\" { delay = %s }\n", tc.variable, tc.value))
		opt.Provider = reg
		got := valuesCodes(check(t, opt))
		if slices.Contains(got, "TFCK_RANGE") != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}
