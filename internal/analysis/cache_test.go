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
