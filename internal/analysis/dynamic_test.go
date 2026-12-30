package analysis

import (
	"testing"

	"github.com/zclconf/go-cty/cty"
)

func evaluateNested(t *testing.T, source string, scope bindings, budget int) (bindings, Report) {
	t.Helper()
	s := &session{ctx: t.Context(), Options: snapshot(t, source), sources: map[string][]byte{}, seen: map[string]bool{}, budget: budget}
	m := s.newModule(nil, ".", "", nil)
	body := s.parse("main.tf", []byte(source)).file.Body
	vals := bindings{}
	m.nested(body, scope, vals)
	return vals, s.finish()
}

func TestDynamicNilScopeAndShadowing(t *testing.T) {
	const source = `dynamic "rule" {
  iterator = local
  for_each = sensitive({ item = 42 })
  content {
    value = local.value
    key = local.key
    dynamic "child" {
      iterator = local
      for_each = [true]
      content { flag = local.value }
    }
  }
}`
	vals, r := evaluateNested(t, source, nil, 10)
	if len(r.Diagnostics) != 0 {
		t.Fatalf("unexpected dynamic diagnostics: %v", r.Diagnostics)
	}
	item := vals["rule"].Index(cty.Zero)
	if !item.GetAttr("value").RawEquals(cty.NumberIntVal(42).Mark("sensitive")) || !item.GetAttr("key").RawEquals(cty.StringVal("item").Mark("sensitive")) || !item.GetAttr("child").Index(cty.Zero).GetAttr("flag").True() {
		t.Fatal("iterator type, mark, or nested shadowing lost")
	}
}

func TestDynamicIncompleteExpansion(t *testing.T) {
	const source = `rule { value = "fixed" }
dynamic "rule" {
  for_each = members
  content { value = rule.value }
}`
	for _, v := range []cty.Value{cty.UnknownVal(cty.List(cty.String)), cty.TupleVal([]cty.Value{cty.StringVal("x"), cty.StringVal("y")})} {
		vals, r := evaluateNested(t, source, bindings{"members": v}, 1)
		if vals["rule"].IsKnown() || r.Deferred != 1 || r.Errors != 0 {
			t.Fatal("partial dynamic expansion claimed an exact block count")
		}
	}
}

func TestDynamicEmptyStaticReferences(t *testing.T) {
	for _, meta := range []string{"", "count = 0", "for_each = {}"} {
		r := check(t, snapshot(t, `resource "example" "sample" {
  `+meta+`
  dynamic "rule" {
    for_each = []
    iterator = local
    labels = [local.key]
    content {
      source = try(var.missing, "fallback")
      version = local.value.unreachable
      dynamic "inner" {
        iterator = var
        for_each = local.value
        content {
          name = var.value
          value = can(module.missing)
        }
      }
      nested { value = data.example.missing.id }
    }
  }
}`))
		var lines []int
		for _, d := range r.Diagnostics {
			if d.Code == "TFCK_REFERENCE" {
				lines = append(lines, d.Range.Line)
			}
		}
		if r.Errors != 3 || len(lines) != 3 || lines[0] != 8 || lines[1] != 15 || lines[2] != 18 {
			t.Fatalf("meta=%q: unexpected diagnostics %v", meta, r.Diagnostics)
		}
	}
}

func TestDynamicIteratorVisibility(t *testing.T) {
	r := check(t, snapshot(t, `resource "example" "sample" {
  count = 0
  dynamic "part" {
    iterator = local
    for_each = local.missing
    content { active = local.value }
  }
  sibling { active = local.value }
}`))
	if len(r.Diagnostics) != 2 || r.Diagnostics[0].Range.Line != 5 || r.Diagnostics[1].Range.Line != 8 {
		t.Fatal("iterator escaped its labels and content")
	}
}
