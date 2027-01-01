package provider

import (
	"math"
	"math/big"
	"testing"
)

func TestBlockCountsSaturate(t *testing.T) {
	values := []uint64{0, 1, 2, 3, math.MaxUint64 - 2, math.MaxUint64 - 1, math.MaxUint64}
	sum := func(a, b uint64) (uint64, bool) {
		n := new(big.Int).Add(new(big.Int).SetUint64(a), new(big.Int).SetUint64(b))
		if n.IsUint64() {
			return n.Uint64(), false
		}
		return math.MaxUint64, true
	}
	for _, lower := range values {
		for _, more := range values {
			wantLeast, _ := sum(lower, more)
			if least, _, _ := blockCounts(lower, math.MaxUint64, more, 0, false); least != wantLeast {
				t.Errorf("%d and %d more: at least %d, want %d", lower, more, least, wantLeast)
			}
			wantSet := lower
			if lower == 0 && more != 0 {
				wantSet = 1
			}
			if least, _, _ := blockCounts(lower, math.MaxUint64, more, 0, true); least != wantSet {
				t.Errorf("%d and %d more, equal or not: at least %d, want %d", lower, more, least, wantSet)
			}
			wantMost, wantOver := sum(lower, more)
			if _, most, over := blockCounts(0, lower, 0, more, false); most != wantMost || over != wantOver {
				t.Errorf("%d and %d more: at most %d %v, want %d %v", lower, more, most, over, wantMost, wantOver)
			}
		}
	}
}
