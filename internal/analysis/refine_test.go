package analysis

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

func TestScalarValidationRefinement(t *testing.T) {
	catalog := filepath.Join(t.TempDir(), "rules.json")
	if e := os.WriteFile(catalog, []byte(`{"version":1,"resources":{"example":{"delay":[{"kind":"integer_range","min":0,"max":900}],"tier":[{"kind":"enum","values":["small","large"]}]}}}`), 0600); e != nil {
		t.Fatal(e)
	}
	reg, e := provider.Load("", catalog)
	if e != nil {
		t.Fatal(e)
	}
	for _, tc := range []struct {
		name, attr, expr, extra, want string
	}{
		{"upper", "delay", "var.x >= 0 && var.x <= 1200", "", "TFCK_RANGE"},
		{"lower", "delay", "-1 <= var.x && 900 >= var.x", "", "TFCK_RANGE"},
		{"strict", "delay", "var.x > -1 && var.x < 901", "", ""},
		{"reversed", "delay", "902 > var.x", "", "TFCK_RANGE"},
		{"guard", "delay", "floor(var.x) == var.x && var.x <= 1000", "", "TFCK_RANGE"},
		{"stronger", "delay", "var.x >= 0 && var.x <= 1200", "var.x <= 900", ""},
		{"empty", "delay", "var.x > 1000 && var.x <= 0", "", ""},
		{"disjunction", "delay", "(var.x > 1000 || var.x <= 0)", "", ""},
		{"complex", "delay", "var.x <= 1200 && var.x % 2 == 0", "", ""},
		{"fraction", "delay", "var.x <= 900.5", "", ""},
		{"overflow", "delay", "var.x > 9223372036854775807", "", ""},
		{"underflow", "delay", "var.x < -9223372036854775808", "", ""},
		{"only lower above maximum", "delay", "var.x >= 901", "", ""},
		{"only upper below minimum", "delay", "var.x <= -1", "", ""},
		{"member", "tier", `contains(["small","other"],var.x)`, "", "TFCK_ENUM"},
		{"either", "tier", `var.x == "small" || "other" == var.x`, "", "TFCK_ENUM"},
		{"subset", "tier", `contains(["large","small"],var.x)`, "", ""},
		{"intersect", "tier", `contains(["small","other"],var.x)`, `var.x == "small"`, ""},
		{"skip", "tier", `contains(["small","other"],var.x)`, `startswith(var.x,"s")`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			typ, def := "number", "1"
			if tc.attr == "tier" {
				typ, def = "string", `"small"`
			}
			src := fmt.Sprintf("variable \"x\" {\n type = %s\n default = %s\n", typ, def)
			for _, cond := range []string{tc.expr, tc.extra} {
				if cond != "" {
					src += fmt.Sprintf(" validation {\n condition = %s\n error_message = \"invalid\"\n }\n", cond)
				}
			}
			src += fmt.Sprintf("}\nresource \"example\" \"item\" { %s = var.x }\n", tc.attr)
			opt := snapshot(t, src)
			opt.Provider = reg
			report := check(t, opt)
			if report.Errors != 0 {
				t.Fatalf("unexpected errors: %+v", report.Diagnostics)
			}
			got := ""
			for _, d := range report.Diagnostics {
				if d.Code == "TFCK_RANGE" || d.Code == "TFCK_ENUM" {
					if d.Severity != "warning" || d.Certainty != "possible" || len(d.Related) != 1 || d.Related[0].Line <= d.Range.Line {
						t.Errorf("bad witness: %+v", d)
					}
					got += d.Code
				}
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q: %+v", got, tc.want, report.Diagnostics)
			}
			opt.Concrete = true
			for _, d := range check(t, opt).Diagnostics {
				if d.Code == "TFCK_RANGE" || d.Code == "TFCK_ENUM" {
					t.Error("unexpected concrete warning")
				}
			}
		})
	}
}

func TestProjectedValidationIntersection(t *testing.T) {
	reg, e := provider.Load("../provider/testdata/aws-schema.json", "../provider/testdata/aws-catalog.json")
	if e != nil {
		t.Fatal(e)
	}
	for _, c := range []struct {
		condition string
		warn      bool
	}{
		{"item.delay < 901", false},
		{"1200 >= item.delay", true},
		{"item.delay > 1200", false},
		{"item.delay < 999 || item.delay == 1200", false},
	} {
		extra := fmt.Sprintf(`
 validation {
 condition = alltrue([for _, item in var.queues : %s])
 error_message = "invalid"
 }
`, c.condition)
		opt := snapshot(t, strings.Replace(queues, "}\nlocals", extra+"}\nlocals", 1))
		opt.Provider = reg
		r := check(t, opt)
		got := false
		for _, d := range r.Diagnostics {
			if d.Code == "TFCK_RANGE" {
				got = true
				if d.Certainty != "possible" || len(d.Related) < 2 {
					t.Error("missing projection trace")
				}
			}
		}
		if got != c.warn || r.Errors != 0 {
			t.Errorf("%s: %+v", c.condition, r.Diagnostics)
		}
	}
}

// A filter can remove the explicit witness before it reaches the assignment.
func TestFilteredValidationProjection(t *testing.T) {
	reg, e := provider.Load("../provider/testdata/aws-schema.json", "../provider/testdata/aws-catalog.json")
	if e != nil {
		t.Fatal(e)
	}
	opt := snapshot(t, strings.Replace(queues, "seconds = q.delay } }", "seconds = q.delay } if q.delay <= 900 }", 1))
	opt.Provider = reg
	r := check(t, opt)
	for _, d := range r.Diagnostics {
		if d.Code == "TFCK_RANGE" || d.Severity == "error" {
			t.Fatalf("filtered witness: %+v", d)
		}
	}
}
