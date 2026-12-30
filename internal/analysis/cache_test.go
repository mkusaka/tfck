package analysis

import (
	"reflect"
	"testing"
)

func TestIncrementalEquivalence(t *testing.T) {
	o := snapshot(t, queues)
	cache := new(SyntaxCache)
	for _, next := range []string{"", "locals { n=var.invalid }", "locals { n=", "locals { n=1 }", ""} {
		if next == "" {
			delete(o.Files, "extra.tf")
		} else {
			o.Files["extra.tf"] = []byte(next)
		}
		o.Cache = nil
		full := check(t, o)
		o.Cache = cache
		for range 2 {
			if !reflect.DeepEqual(full, check(t, o)) {
				t.Fatal("stale result")
			}
		}
	}
}

func TestCachedBindingsEquivalent(t *testing.T) {
	cache := new(SyntaxCache)
	o := snapshot(t, `locals {
  number = 1
  flag = true
  label = "fixed"
  absent = null
  ref = local.number
  indirect = local.ref
  dependent = var.n + local.indirect
}
variable "n" { type = number }
output "result" { value = local.dependent }
`)
	o.Query = "local.dependent"
	o.Concrete = true
	o.Vars = []string{"values.tfvars"}
	// Reuse the exact same source while changing external inputs, trace
	// consumers and duplicate declarations, then return to the prior edit.
	for _, v := range []string{"n=2", "n=null", "n=3", "n=2"} {
		o.Files["values.tfvars"] = []byte(v)
		for _, extra := range []string{"locals { number = 2 }", "locals { other = local.absent }", ""} {
			o.Files["second.tf"] = []byte(extra)
			for _, trace := range []bool{false, true, false} {
				o.Trace = trace
				o.Cache = nil
				fresh := check(t, o)
				o.Cache = cache
				if !reflect.DeepEqual(fresh, check(t, o)) {
					t.Fatal("cached and cold bindings differ")
				}
			}
		}
	}
}

func TestSharedSyntaxAcrossEditors(t *testing.T) {
	cache := new(SyntaxCache)
	for _, trace := range []bool{false, true, false, true} {
		t.Run("snapshot", func(t *testing.T) {
			t.Parallel()
			o := snapshot(t, `locals {
    name = "example"
    number = 42
    alias = local.number
   }`)
			o.Trace = trace
			o.Query = "local.alias"
			want := check(t, o)
			o.Cache = cache
			for range 8 {
				if !reflect.DeepEqual(want, check(t, o)) {
					t.Fatal("shared cache changed results")
				}
			}
		})
	}
}
