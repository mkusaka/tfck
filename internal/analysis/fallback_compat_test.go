package analysis

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Terraform 1.15 accepts constant strings convertible to bool for nullable.
// Pass null through a variable file, because a command-line string input
// named "null" is a string value.
func TestQuotedNullableCompatibility(t *testing.T) {
	opt := snapshot(t, "")
	opt.Query = "var.x"
	opt.Concrete = true
	opt.Vars = []string{"case.tfvars"}
	if err := os.WriteFile(filepath.Join(opt.Root, opt.Vars[0]), []byte("x=null\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ literal, kind string }{
		{`"false"`, "non_null"}, {`"0"`, "non_null"}, {`"true"`, "null"}, {`"1"`, "null"},
		{"null", ""}, {"1", ""}, {"0", ""}, {`"FALSE"`, ""}, {`"false "`, ""},
	} {
		opt.Files["main.tf"] = fmt.Appendf(nil, `variable "x" {
 type = string
 default = "fallback"
 nullable = %s
}`, tc.literal)
		r := check(t, opt)
		if tc.kind == "" {
			if r.Errors == 0 {
				t.Errorf("accepted invalid nullable flag %s", tc.literal)
			}
			continue
		}
		if r.Errors != 0 || r.Answer == nil || r.Answer.Nullability != tc.kind {
			t.Errorf("nullable %s: %+v %+v", tc.literal, r.Answer, r.Diagnostics)
		}
	}
}

func TestCatchableAndStaticErrors(t *testing.T) {
	for _, tc := range []struct {
		expr  string
		fails bool
	}{
		{`try(var.missing,1)`, true},
		{`can(var.missing)`, true},
		{`coalesce(null,"")`, true},
		{`coalesce("",null)`, true},
		{`can(coalesce(null,""))`, false},
		{`try(tonumber("x"),1,2)`, false},
		{`try(1)`, false},
		{`can(null)`, false},
		{`lookup({a=null},"a","missing")`, false},
	} {
		opt := snapshot(t, "output \"result\" { value = "+tc.expr+" }")
		r := check(t, opt)
		if (r.Errors > 0) != tc.fails {
			t.Errorf("%s errors: %+v", tc.expr, r.Diagnostics)
		}
	}
}
