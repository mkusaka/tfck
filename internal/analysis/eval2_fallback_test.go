package analysis

import (
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

func TestEval2FallbackSites(t *testing.T) {
	const input = `variable "nullable" { type = string }
variable "obj" {
  type = object({ key = optional(string) })
  nullable = false
}
variable "map" {
  type = map(string)
  nullable = false
}
variable "key" {
  type = string
  nullable = false
}
locals {
  none = null
  list = tolist([1])
  map = tomap({ key = 1 })
  set = toset([1])
  marked = tolist([sensitive(1)])
}`
	for _, tc := range []struct {
		expr, want string
	}{
		{`local.none == null ? "live" : "dead"`, `TFCK_NULL_BRANCH:"dead"`},
		{`local.none != null ? "dead" : "live"`, `TFCK_NULL_BRANCH:"dead"`},
		{`var.key == null ? "dead" : var.key`, `TFCK_NULL_BRANCH:"dead"`},
		{`var.key != "plain" ? "left" : "right"`, ``},
		{`[var.nullable != null ? can(var.nullable) : false, can(var.nullable)]`, `TFCK_CAN:can(var.nullable),TFCK_CAN:can(var.nullable)`},
		{`try(var.nullable, "dead")`, `TFCK_TRY:"dead"`},
		{`try(null, "dead")`, `TFCK_TRY:"dead"`},
		{`try(var.map["key"], "live")`, ``},
		{`can(core::lookup(var.map, var.key, null))`, `TFCK_CAN:can(core::lookup(var.map, var.key, null))`},
		{`can(lookup(var.map, var.key, []))`, ``},
		{`can(lookup(var.map, var.nullable, "default"))`, ``},
		{`lookup(var.obj, "key", "dead")`, `TFCK_LOOKUP:"dead"`},
		{`lookup(var.obj, "key", var.map["may_fail"])`, ``},
		{`lookup(var.obj, "${var.key}", "live")`, ``},
		{`coalesce("first", "dead")`, `TFCK_COALESCE:"dead"`},
		{`coalesce("first", 1)`, ``},
		{`coalesce(var.map["may_fail"], "")`, ``},
		{`coalescelist([], [1], [2])`, `TFCK_COALESCELIST:[],TFCK_COALESCELIST:[2]`},
		{`coalescelist([], [1])`, `TFCK_COALESCELIST:[]`},
		{`coalescelist([1])`, ``},
		{`tolist(local.list)`, `TFCK_CONVERSION:tolist(local.list):safe`},
		{`tomap(local.map)`, `TFCK_CONVERSION:tomap(local.map):safe`},
		{`core::toset(local.set)`, `TFCK_CONVERSION:core::toset(local.set):safe`},
		{`tolist(local.marked)`, `TFCK_CONVERSION:tolist(local.marked)`},
	} {
		line := "locals { result = " + tc.expr + " }"
		opt := snapshot(t, input+"\n"+line+"\n")
		opt.FixSources = true
		var sites []string
		for _, d := range check(t, opt).Diagnostics {
			if d.Range.Line != strings.Count(input, "\n")+2 || !slices.Contains([]string{"TFCK_TRY", "TFCK_CAN", "TFCK_LOOKUP", "TFCK_COALESCE", "TFCK_COALESCELIST", "TFCK_NULL_BRANCH", "TFCK_CONVERSION"}, d.Code) {
				continue
			}
			if d.Range.Column < 1 || d.Range.EndColumn > len(line)+1 || d.Range.EndColumn < d.Range.Column {
				t.Fatalf("%s: bad range %v", tc.expr, d.Range)
			}
			site := d.Code + ":" + line[d.Range.Column-1:d.Range.EndColumn-1]
			if d.IdentityConversion {
				site += ":safe"
			}
			sites = append(sites, site)
		}
		if got := strings.Join(sites, ","); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.expr, got, tc.want)
		}
	}
}

func TestEval2DynamicIteratorShape(t *testing.T) {
	const src = `resource "example" "sample" {
  for_each = var.records
  outside = can(each.value.items)
  wrapper {
    dynamic "outer" {
      for_each = each.value.items
      iterator = each
      labels = [try(each.value.lable, "fallback")]
      content {
        typo = can(each.value.lable)
        dynamic "inner" {
          for_each = each.value.children
          content {
            from_outer = can(each.value.label)
            typo = try(inner.value.detal, null)
          }
        }
      }
    }
  }
}`
	f, ds := hclsyntax.ParseConfig([]byte(src), "main.tf", hcl.InitialPos)
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	res := f.Body.(*hclsyntax.Body).Blocks[0]
	row := cty.Object(map[string]cty.Type{
		"label":    cty.String,
		"children": cty.List(cty.Object(map[string]cty.Type{"detail": cty.String})),
	})
	records := cty.Map(cty.Object(map[string]cty.Type{"items": cty.List(row)}))
	m := &module{session: &session{ctx: t.Context(), Options: (Options{}).withShared(), sources: map[string][]byte{"main.tf": []byte(src)}, seen: map[string]bool{}},
		current: &decl{block: &hcl.Block{Type: res.Type, Body: res.Body}},
		items:   map[string]*decl{"var.records": {done: true, val: cty.UnknownVal(records), exact: records}},
	}
	outer := res.Body.Blocks[0].Body.Blocks[0].Body
	content := outer.Blocks[0].Body
	inner := content.Blocks[0].Body.Blocks[0].Body
	for _, call := range []struct {
		expr hcl.Expression
		vars bindings
		want string
	}{
		{res.Body.Attributes["outside"].Expr, bindings{"each": cty.DynamicVal}, ""},
		{outer.Attributes["labels"].Expr, bindings{"each": cty.DynamicVal}, "label"},
		{content.Attributes["typo"].Expr, bindings{"each": cty.DynamicVal}, "label"},
		{inner.Attributes["from_outer"].Expr, bindings{"each": cty.DynamicVal, "inner": cty.DynamicVal}, ""},
		{inner.Attributes["typo"].Expr, bindings{"each": cty.DynamicVal, "inner": cty.DynamicVal}, "detail"},
		{inner.Attributes["typo"].Expr, bindings{"each": cty.DynamicVal}, ""},
	} {
		m.report.Diagnostics = nil
		clear(m.seen)
		m.fallback(call.expr, nil, call.vars)
		var suggestions []string
		for _, d := range m.report.Diagnostics {
			if d.Code == "TFCK_HIDDEN_ATTRIBUTE" {
				suggestions = append(suggestions, d.Suggestion)
			}
		}
		if got := strings.Join(suggestions, ","); got != call.want {
			t.Errorf("%s, with %v: suggestions %q, want %q", call.expr.Range(), sorted(call.vars), got, call.want)
		}
	}
}

func TestEval2NullGuardDoesNotEscape(t *testing.T) {
	const src = `variable "value" { type = string }
locals {
  result = [var.value != null ? (var.value != null ? 1 : 2) : 3, var.value != null ? 4 : 5]
}`
	opt := snapshot(t, src)
	var caught []string
	line := strings.Split(src, "\n")[2]
	for _, d := range check(t, opt).Diagnostics {
		if d.Code == "TFCK_NULL_BRANCH" {
			if d.Range.Line != 3 || d.Range.Column < 1 || d.Range.EndColumn > len(line)+1 || d.Range.EndColumn < d.Range.Column {
				t.Fatalf("wrong branch range: %v", d.Range)
			}
			caught = append(caught, line[d.Range.Column-1:d.Range.EndColumn-1])
		}
	}
	if !slices.Equal(caught, []string{"2"}) {
		t.Fatalf("only the branch inside the non-null guard is known dead; got %q", caught)
	}
}
