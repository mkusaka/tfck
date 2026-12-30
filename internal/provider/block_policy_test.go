package provider

import (
	"math"
	"testing"
)

func TestBlockCardinality(t *testing.T) {
	for lower := uint64(0); lower <= 4; lower++ {
		for upper := lower; upper <= 4; upper++ {
			for minItems := uint64(0); minItems <= 4; minItems++ {
				for maxItems := uint64(0); maxItems <= 4; maxItems++ {
					for _, unknown := range []bool{false, true} {
						var valid, invalid bool
						// Five covers the unbounded tail: all larger counts agree with it.
						for n := lower; n <= 5 && (unknown || n <= upper); n++ {
							if n >= minItems && (maxItems == 0 || n <= maxItems) {
								valid = true
							} else {
								invalid = true
							}
						}
						checkBlockCardinality(t, lower, upper, minItems, maxItems, unknown, !valid, valid && invalid)
					}
				}
			}
		}
	}
	const top = math.MaxUint64
	checkBlockCardinality(t, top, top, top, top, false, false, false)
	checkBlockCardinality(t, top, top, top, top, true, false, true)
	checkBlockCardinality(t, top, 0, top, 0, true, false, false)
	checkBlockCardinality(t, top, 0, 0, top-1, true, true, false)
	checkBlockCardinality(t, top-1, top-1, top, 0, false, true, false)
	checkBlockCardinality(t, top-1, top, top, top, false, false, true)
	checkBlockCardinality(t, 0, top, top, top-1, false, true, false)
}

func checkBlockCardinality(t *testing.T, lower, upper, minItems, maxItems uint64, unknown, wantFail, wantDefer bool) {
	t.Helper()
	fail, deferCheck := blockCardinality(lower, upper, minItems, maxItems, unknown)
	if fail != wantFail || deferCheck != wantDefer {
		t.Fatalf("counts [%d, %d], unknown=%v, limits [%d, %d]: got fail=%v defer=%v; want %v %v", lower, upper, unknown, minItems, maxItems, fail, deferCheck, wantFail, wantDefer)
	}
}
