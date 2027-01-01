package analysis

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

func TestActionDiagnostics(t *testing.T) {
	reg, err := provider.Load("testdata/language_schema.json", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, kind, config string
		code, severity     string
		line               int
	}{
		{"unavailable schema", "missing_run", `{"test":0}`, "TFCK_SCOPE", "deferred", 1},
		{"known missing type", "ex_missing", `{}`, "TFCK-V013", "error", 1},
		{"nested field range", "ex_run", "{\n  \"arg\": 1,\n  \"step\": [{\n    \"n\": \"not a number\"\n  }]\n}", "TFCK-V006", "error", 4},
		{"malformed block shape", "ex_run", "{\n  \"arg\": 1,\n  \"step\": true\n}", "TFCK_EXPRESSION", "error", 3},
		{"dynamic JSON", "ex_run", "{\n  \"dynamic\": {\"step\": {}}\n}", "TFCK_SCOPE", "deferred", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt := snapshot(t, "")
			opt.Provider = reg
			opt.Files["action.tf.json"] = fmt.Appendf(nil, `{"action":{%q:{"sample":{"config":%s}}}}`, tc.kind, tc.config)
			r := check(t, opt)
			count := 0
			for _, d := range r.Diagnostics {
				if d.Code == tc.code && d.Severity == tc.severity && d.Range.Line == tc.line && d.Range.File == "action.tf.json" {
					count++
				} else if d.Code == "TFCK_SCOPE" || d.Severity == "error" {
					t.Errorf("unexpected diagnostic: %+v", d)
				}
			}
			if count != 1 {
				t.Fatalf("want one %s %s at line %d, got %+v", tc.severity, tc.code, tc.line, r.Diagnostics)
			}
		})
	}
}

func TestActionChecksOnlyReadyPublicKeys(t *testing.T) {
	f, ds := hclsyntax.ParseConfig([]byte(`action "sample_run" "one" { for_each = { known = 1 } }`), "main.tf", hcl.InitialPos)
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	action := f.Body.(*hclsyntax.Body).Blocks[0].AsHCLBlock()
	for _, tc := range []struct {
		name           string
		done, canceled bool
	}{
		{"ready", true, false}, {"not yet evaluated", false, false}, {"canceled", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.canceled {
				cancel()
			}
			s := &session{Options: Options{syntaxMemo: new(syntaxMemo)}, ctx: ctx, seen: map[string]bool{}}
			m := &module{session: s, items: map[string]*decl{
				"action.sample_run.one": {block: action, val: cty.ObjectVal(bindings{"known": cty.EmptyObjectVal})},
			}}
			d := &decl{block: &hcl.Block{Body: &hclsyntax.Body{}}, done: tc.done, val: cty.EmptyObjectVal}
			m.actionTriggers = []triggeredAction{{d, block2Expr(t, `action.sample_run.one["missing"]`)}}
			m.checkActionInstances()
			if n := s.report.Errors; (n == 1) != (tc.done && !tc.canceled) || n > 1 {
				t.Fatalf("wrong errors while checking actions: %+v", s.report.Diagnostics)
			}
			before := s.report.Errors
			m.checkActionInstance(block2Expr(t, `action.sample_run.one[each.key]`), eachBindings(cty.StringVal("secret-key").Mark("sensitive"), cty.True), false)
			if s.report.Errors != before {
				t.Fatal("inferred an instance from a sensitive key")
			}
		})
	}
}

func TestActionWithoutSchemaChecksReferences(t *testing.T) {
	opt := snapshot(t, `action "sample_missing" "one" {
  config { x = var.missing }
}`)
	var got []string
	for _, d := range check(t, opt).Diagnostics {
		got = append(got, d.Code)
	}
	if !slices.Equal(got, []string{"TFCK_SCOPE", "TFCK_REFERENCE"}) {
		t.Fatalf("schema availability must not hide missing references: %v", got)
	}
}

func TestActionInstanceCertainty(t *testing.T) {
	reg, err := provider.Load("testdata/language_schema.json", "")
	if err != nil {
		t.Fatal(err)
	}
	const src = `variable "size" { type = number }
variable "keys" { type = set(string) }
action "ex_run" "one" {
  count = 1
  config { arg = 1 }
}
resource "terraform_data" "r" {
  %s
  lifecycle {
    action_trigger {
      events = [after_create]
      actions = [action.ex_run.one[%s]]
    }
  }
}
resource "terraform_data" "z" {
  lifecycle {
    action_trigger {
      events = [after_create]
      actions = [action.ex_run.one[2]]
    }
  }
}
`
	for _, tc := range []struct {
		expansion, index string
		want             []string
	}{
		{"count = 1", "count.index", nil},
		{"count = 2", "count.index", []string{"definite"}},
		{"count = 0", "2", nil},
		{"count = var.size", "2", []string{"possible"}},
		{"count = var.size", "count.index", nil},
		{"for_each = var.keys", "2", []string{"possible"}},
		{"for_each = {}", "2", nil},
	} {
		t.Run(tc.expansion+"/"+tc.index, func(t *testing.T) {
			opt := snapshot(t, fmt.Sprintf(src, tc.expansion, tc.index))
			opt.Provider = reg
			var got []string
			for _, d := range check(t, opt).Diagnostics {
				if d.Code == "TFCK_REFERENCE" && strings.HasPrefix(d.Message, "Action instance") {
					got = append(got, d.Certainty)
				}
			}
			want := append(slices.Clone(tc.want), "definite")
			if !slices.Equal(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
		})
	}
}
