package analysis

import (
	"math"
	"testing"
)

func TestTightenBounds(t *testing.T) {
	points := []int64{math.MinInt64, math.MinInt64 + 1, -2, -1, 0, 1, 2, math.MaxInt64 - 1, math.MaxInt64}
	for _, op := range []struct {
		name                      string
		less, more, equal, strict bool
		allows                    func(int64, int64) bool
	}{
		{"<", true, false, false, true, func(x, n int64) bool { return x < n }},
		{"<=", true, false, false, false, func(x, n int64) bool { return x <= n }},
		{">", false, true, false, true, func(x, n int64) bool { return x > n }},
		{">=", false, true, false, false, func(x, n int64) bool { return x >= n }},
		{"==", false, false, true, false, func(x, n int64) bool { return x == n }},
	} {
		for _, lower := range points {
			for _, upper := range points {
				for _, n := range points {
					lo, hi, setLower, setUpper, ok := tightenBounds(lower, upper, n, op.less, op.more, op.equal, op.strict)
					wantOK := !(op.name == "<" && n == math.MinInt64 || op.name == ">" && n == math.MaxInt64)
					if ok != wantOK || lo < lower || hi > upper {
						t.Fatalf("[%d, %d] with x %s %d became [%d, %d], ok=%v", lower, upper, op.name, n, lo, hi, ok)
					}
					for _, x := range points {
						if (lo <= x && x <= hi) != (lower <= x && x <= upper && op.allows(x, n)) {
							t.Fatalf("[%d, %d] with x %s %d became [%d, %d]: wrong membership for %d", lower, upper, op.name, n, lo, hi, x)
						}
					}
					if ok {
						// The adjacent value distinguishes ties from already tighter bounds.
						wantLower := op.more && (lower == math.MinInt64 || !op.allows(lower-1, n)) || op.equal && lower <= n
						wantUpper := op.less && (upper == math.MaxInt64 || !op.allows(upper+1, n)) || op.equal && upper >= n
						if setLower != wantLower || setUpper != wantUpper {
							t.Fatalf("[%d, %d] with x %s %d: wrong provenance (%v, %v)", lower, upper, op.name, n, setLower, setUpper)
						}
					}
				}
			}
		}
	}
}

func TestIntegerRangeWitness(t *testing.T) {
	for lower := int64(-2); lower <= 2; lower++ {
		for upper := lower; upper <= 2; upper++ {
			for minimum := int64(-2); minimum <= 2; minimum++ {
				for maximum := minimum; maximum <= 2; maximum++ {
					for flags := range 4 {
						lowerKnown, upperKnown := flags&1 != 0, flags&2 != 0
						value, fromUpper, found := integerRangeWitness(lower, upper, minimum, maximum, lowerKnown, upperKnown)
						wantUpper := upperKnown && upper > maximum
						wantLower := lowerKnown && lower < minimum
						if found != (wantUpper || wantLower) || fromUpper != wantUpper ||
							(found && (value < lower || value > upper || (minimum <= value && value <= maximum))) ||
							(wantUpper && value != upper) || (!wantUpper && wantLower && value != lower) {
							t.Fatalf("[%d, %d] (known endpoints: %v, %v) against [%d, %d]: got (%d, %v, %v)", lower, upper, lowerKnown, upperKnown, minimum, maximum, value, fromUpper, found)
						}
					}
				}
			}
		}
	}
}
