package analysis

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/mkusaka/tfck/internal/provider"
)

func TestLiveValidationWitnesses(t *testing.T) {
	binary := os.Getenv("TFCK_TEST_FIXTURE")
	if binary == "" {
		t.Skip("set TFCK_TEST_FIXTURE to the local protocol fixture")
	}
	catalog := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(catalog, []byte(`{"version":1,"resources":{"fixture_probe":{"delay":[{"kind":"integer_range","min":0,"max":900}]}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	live, err := provider.Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	if err := live.Attach(t.Context(), binary); err != nil {
		t.Fatal(err)
	}
	withCatalog, err := provider.Load("", catalog)
	if err != nil {
		t.Fatal(err)
	}
	defer withCatalog.Close()
	if err := withCatalog.Attach(t.Context(), binary); err != nil {
		t.Fatal(err)
	}
	const direct = `variable "x" {
 type = %s
 default = %s
 %s
 validation {
  condition = %s
  error_message = "invalid"
 }
}
variable "other" { type = string }
resource "fixture_probe" "item" {
 %s = var.x
 gate = %q
 other = var.other
}
`
	for _, tc := range []struct {
		name, attr, typ, def, flag, cond, gate, code, actual string
		concrete, explicit, catalog                          bool
	}{
		{name: "upper", attr: "delay", typ: "number", def: "900", cond: "var.x >= 0 && var.x <= 1200", gate: "strict", code: "TFCK_RANGE", actual: "1200"},
		{name: "lower", attr: "delay", typ: "number", def: "0", cond: "var.x >= -1", gate: "strict", code: "TFCK_RANGE", actual: "-1"},
		{name: "valid", attr: "delay", typ: "number", def: "900", cond: "var.x >= 0 && var.x <= 900", gate: "strict"},
		{name: "keeps representative block", attr: "delay", typ: "number", def: "900", cond: "var.x <= 1200", gate: "nested", code: "TFCK_RANGE", actual: "1200"},
		{name: "private sibling", attr: "delay", typ: "number", def: "900", cond: "var.x <= 1200", gate: "strict", code: "TFCK_RANGE"},
		{name: "enum", attr: "label", typ: "string", def: `"ok"`, cond: `contains(["ok", "bad", "worse"], var.x)`, gate: "strict", code: "TFCK_ENUM", actual: `"bad"|"worse"`},
		{name: "baseline", attr: "delay", typ: "number", def: "0", cond: "var.x <= 1200", gate: "baseline"},
		{name: "other attribute", attr: "delay", typ: "number", def: "0", cond: "var.x <= 1200", gate: "other"},
		{name: "allowed by sibling", attr: "delay", typ: "number", def: "0", cond: "var.x <= 1200", gate: "relaxed"},
		{name: "sensitive", attr: "delay", typ: "number", def: "0", flag: "sensitive = true", cond: "var.x <= 1200", gate: "strict"},
		{name: "ephemeral", attr: "delay", typ: "number", def: "0", flag: "ephemeral = true", cond: "var.x <= 1200", gate: "strict"},
		{name: "concrete", attr: "delay", typ: "number", def: "0", cond: "var.x <= 1200", gate: "strict", concrete: true},
		{name: "explicit", attr: "delay", typ: "number", def: "0", cond: "var.x <= 1200", gate: "strict", explicit: true},
		{name: "catalog overlap", attr: "delay", typ: "number", def: "0", cond: "var.x <= 1200", gate: "strict", code: "TFCK_RANGE", actual: "1200", catalog: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := fmt.Sprintf(direct, tc.typ, tc.def, tc.flag, tc.cond, tc.attr, tc.gate)
			if tc.gate == "nested" {
				src = strings.TrimSuffix(src, "}\n") + `  rule { cidr = "static" }
  dynamic "rule" {
    for_each = var.rules
    content { cidr = rule.value }
  }
}
variable "rules" { type = list(string) }
`
			}
			if tc.concrete || tc.explicit {
				src = strings.Replace(src, `variable "other" { type = string }`, `variable "other" { default = null }`, 1)
			}
			if tc.name == "private sibling" {
				src = strings.Replace(src, "other = var.other", "other = sensitive(var.other)", 1)
			}
			opt := snapshot(t, src)
			opt.Provider = live
			if tc.catalog {
				opt.Provider = withCatalog
			}
			opt.Concrete = tc.concrete
			if tc.explicit {
				opt.Vars = []string{"inputs.tfvars"}
				opt.Files["inputs.tfvars"] = []byte("x = 900\n")
			}
			r := check(t, opt)
			wantErrors := 0
			if tc.gate == "baseline" || tc.name == "ephemeral" { // The probed argument is not write-only.
				wantErrors = 1
			}
			if r.Errors != wantErrors {
				t.Fatalf("unexpected errors: %+v", r.Diagnostics)
			}
			expected := ""
			if tc.catalog {
				expected = "integer between 0 and 900"
			}
			var actual []string
			wantCount := 0
			if tc.code != "" {
				wantCount = len(strings.Split(tc.actual, "|"))
			}
			for _, d := range r.Diagnostics {
				if d.Code != "TFCK_RANGE" && d.Code != "TFCK_ENUM" {
					continue
				}
				wantMessage := "private provider detail"
				if tc.name == "private sibling" {
					wantMessage = ""
				}
				if d.Code != tc.code || d.Severity != "warning" || d.Certainty != "possible" || d.Range.Line != 6 || len(d.Related) != 1 || d.Related[0].Line != 12 || d.Expected != expected || d.ProviderMessage != wantMessage {
					t.Errorf("unexpected witness: %+v", d)
				}
				actual = append(actual, d.Actual)
			}
			if got := strings.Join(actual, "|"); got != tc.actual || len(actual) != wantCount {
				t.Fatalf("got %q, want %q: %+v", got, tc.actual, r.Diagnostics)
			}
		})
	}

	t.Run("one probe for repeated assignments", func(t *testing.T) {
		src := fmt.Sprintf(direct, "number", "0", "", "var.x <= 1200", "delay", "strict")
		_, resource, _ := strings.Cut(src, "resource ")
		opt := snapshot(t, src+"resource "+strings.Replace(resource, `"item"`, `"second"`, 1))
		opt.Provider = live
		for range 2 { // A new analysis using the same registry must probe again.
			r := check(t, opt)
			count := 0
			for _, d := range r.Diagnostics {
				if d.Code == "TFCK_RANGE" {
					count++
				}
			}
			if count != 1 || r.Errors != 0 {
				t.Fatal(r.Diagnostics)
			}
		}
	})

	for _, max := range []string{"1200", "900"} {
		t.Run("projected "+max, func(t *testing.T) {
			src := strings.NewReplacer("aws_sqs_queue", "fixture_probe", "name = each.key", "gate = \"strict\"\n other = each.key", "delay_seconds", "delay", "1200", max).Replace(queues)
			opt := snapshot(t, src)
			opt.Provider = live
			r := check(t, opt)
			count := 0
			for _, d := range r.Diagnostics {
				if d.Code == "TFCK_RANGE" {
					count++
					if d.Range.Line != 4 || d.Severity != "warning" || d.Certainty != "possible" || d.Actual != max || len(d.Related) != 2 {
						t.Errorf("unexpected projected witness: %+v", d)
					}
				}
			}
			if (count == 1) != (max == "1200") || count > 1 || r.Errors != 0 {
				t.Fatal(r.Diagnostics)
			}
		})
	}
}

func TestValidationWitnessLimit(t *testing.T) {
	domain := newDomain("var.x")
	domain.choices = map[string]hcl.Range{}
	for i := 23; i >= 0; i-- {
		domain.choices[fmt.Sprintf("choice%02d", i)] = hcl.Range{Filename: "main.tf"}
	}
	witnesses := domain.witnesses()
	if len(witnesses) != 16 {
		t.Fatalf("got %d witnesses, want 16", len(witnesses))
	}
	for i, w := range witnesses {
		if want := fmt.Sprintf("choice%02d", i); w.value.AsString() != want {
			t.Fatalf("got %q, want %q", w.value.AsString(), want)
		}
	}
}
