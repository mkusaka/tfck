package analysis

import (
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

func TestMoveCycleAgreesWithAddressWalk(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for trial := range 48 {
		const size = 8
		next, reverse := rng.Perm(size), rng.Perm(size)
		var moves []moveStatement
		edges := map[int]int{}
		for _, from := range reverse[:1+trial%size] {
			to := next[from]
			if from == to {
				continue
			}
			edges[from] = to
			address := func(i int) stateAddress { return stateAddress{{"terraform_data.r", cty.NumberIntVal(int64(i))}} }
			at := hcl.Range{Filename: "main.tf", Start: hcl.Pos{Line: from + 1}, End: hcl.Pos{Line: from + 1}}
			moves = append(moves, moveStatement{from: address(from), to: address(to), fromPos: at, toPos: at})
		}
		// Following one concrete address at a time cannot revisit an address in an acyclic set of moves.
		cycle := false
		for from := range size {
			for seen := map[int]bool{}; ; {
				if seen[from] {
					cycle = true
					break
				}
				seen[from] = true
				to, ok := edges[from]
				if !ok {
					break
				}
				from = to
			}
		}
		s := &session{ctx: t.Context(), seen: map[string]bool{}}
		(&module{session: s}).checkMoveCycles(moves)
		if got := s.report.Errors > 0; got != cycle {
			t.Fatalf("moves %v: cycle = %t, want %t", edges, got, cycle)
		}
	}
}

func TestImportIdentityAndID(t *testing.T) {
	const cfg = `terraform {
  required_providers { sample = { source = "example/sample" } }
}
variable "id" { type = string }
resource "sample_item" "a" {}
resource "sample_item" "b" {}
resource "sample_item" "instances" { count = 1 }
`
	const schema = `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/example/sample":{
  "resource_schemas":{"sample_item":{"block":{}}},
  "resource_identity_schemas":{"sample_item":{"attributes":{"id":{"type":"string","required_for_import":true}}}}
}}}`
	reg, err := provider.Load(filepath.Join(languageTree(t, map[string]string{"schema.json": schema}), "schema.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	imp := func(target, arg string) string { return fmt.Sprintf("import {\n to = %s\n %s\n}\n", target, arg) }
	for _, tc := range []struct{ name, body, want string }{
		{"required identity field", imp("sample_item.a", `identity = {}`), "Import identity does not match the provider identity schema"},
		{"map identity", imp("sample_item.a", `identity = tomap({ id = "item" })`), ""},
		{"invalid ID", imp("sample_item.a", `id = ["item"]`), "Invalid import id argument"},
		{"unknown ID", imp("sample_item.a", `id = var.id`), "Import id is unknown"},
		{"duplicate ID", imp("sample_item.a", `id = "private-import-id"`) + imp("sample_item.b", `id = "private-import-id"`), "Another import gives the same object to a second resource"},
		{"missing instance declaration", imp("sample_item.missing[0]", `id = "item"`), "Configuration for import target does not exist"},
		{"missing for_each declaration", imp("sample_item.missing", "id = each.value\n for_each = { a = \"item\" }"), "Configuration for import target does not exist"},
		{"missing singleton declaration", imp("sample_item.missing", `id = "item"`), "Configuration for import target does not exist; terraform plan requires a declaration without -generate-config-out"},
		{"ephemeral target", imp("ephemeral.sample_item.a", `id = "item"`), "Invalid import target"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt := snapshot(t, cfg+tc.body)
			opt.Provider = reg
			r := check(t, opt)
			var got []string
			for _, d := range r.Diagnostics {
				if strings.Contains(fmt.Sprintf("%+v", d), "private-import-id") {
					t.Fatal("import ID leaked into a diagnostic")
				}
				if d.Code == "TFCK_IMPORT" || d.Code == "TFCK_EVAL" || d.Code == "TFCK_SCOPE" {
					got = append(got, d.Message)
				}
			}
			if strings.Join(got, "; ") != tc.want {
				t.Fatalf("got %v, want %q", got, tc.want)
			}
		})
	}
}

func TestImportForEachKeepsKnownKeys(t *testing.T) {
	const src = `variable "ids" { type = map(string) }
variable "id" { type = string }
resource "terraform_data" "available" { for_each = { one = true } }
resource "terraform_data" "unknown" { for_each = var.ids }
import {
  for_each = { one = var.id, missing = "actual-id" }
  to = terraform_data.available[each.key]
  id = each.value
}
import {
  for_each = var.ids
  to = terraform_data.unknown[each.key]
  id = each.value
}
`
	want := []string{
		"6 Import for_each needs plan-known keys and values",
		"7 Configuration for import target instance does not exist",
		"8 Import id is unknown",
		"11 Import for_each needs plan-known keys and values",
		"12 Import target instance could not be checked because its instance keys are unknown",
		"13 Import id is unknown",
	}
	var got []string
	for _, d := range check(t, snapshot(t, src)).Diagnostics {
		if strings.HasPrefix(d.Message, "Import ") || strings.HasPrefix(d.Message, "Configuration for import ") {
			got = append(got, fmt.Sprintf("%d %s", d.Range.Line, d.Message))
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestMoveNestingUsesMatchingModuleKeys(t *testing.T) {
	addr := func(src string) stateAddress {
		t.Helper()
		tr, ds := hcl.AbsTraversalForExpr(block2Expr(t, src))
		if ds.HasErrors() {
			t.Fatal(ds)
		}
		a, bad := parseStateAddress(tr)
		if a == nil || bad != nil {
			t.Fatalf("bad address: %s", src)
		}
		return a
	}
	for _, tc := range []struct {
		inner, outer       string
		innerAll, outerAll bool
		want               bool
	}{
		{`module.m["x"].thing.r`, `module.m`, true, true, true},
		{`module.m["x"].thing.r`, `module.m["x"]`, true, false, true},
		{`module.m["x"].thing.r`, `module.m["y"]`, true, false, false},
		{`module.m["x"].thing.r[0]`, `module.m["y"].thing.r`, false, true, false},
		{`module.m["x"].thing.r[0]`, `module.m["x"].thing.r`, false, true, true},
		{`module.m["x"].thing.r`, `module.m["x"].thing.r`, true, true, false},
		{`module.m["x"]`, `module.m`, false, true, false},
		{`module.m["x"]`, `module.m.module.child`, false, true, false},
	} {
		if got := moveNested(addr(tc.inner), addr(tc.outer), tc.innerAll, tc.outerAll); got != tc.want {
			t.Errorf("%s inside %s = %t, want %t", tc.inner, tc.outer, got, tc.want)
		}
	}
}

func TestReplacementUsesConvertedValues(t *testing.T) {
	for _, tc := range []struct {
		name, old, new string
		want           bool
	}{
		{"same after conversion", `1`, `"1"`, false},
		{"different after conversion", `1`, `"2"`, true},
		{"null to value", `null`, `1`, false},
		{"value to null", `1`, `null`, false},
		{"failed old conversion", `"not a number"`, `1`, false},
		{"failed new conversion", `1`, `"not a number"`, false},
		{"old value marked", `secret`, `1`, false},
		{"new value marked", `1`, `secret`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &session{Options: Options{syntaxMemo: new(syntaxMemo)}, ctx: t.Context(), seen: map[string]bool{}}
			m := &module{session: s, base: &hcl.EvalContext{Variables: bindings{"secret": cty.NumberIntVal(2).Mark("sensitive")}}}
			e := &objectEntry{owner: m}
			details, got := changedArgument(e, e, &hcl.Attribute{Expr: block2Expr(t, tc.old)}, &hcl.Attribute{Expr: block2Expr(t, tc.new)}, cty.Number)
			if got != tc.want || tc.want && details.Actual != "2, was 1" {
				t.Fatalf("changed=%t, details=%+v", got, details)
			}
			if !tc.want && strings.Contains(tc.name, "marked") && details.Actual != "" {
				t.Fatal("marked value leaked")
			}
		})
	}
}
