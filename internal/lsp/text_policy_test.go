package lsp

import (
	"math"
	"testing"
)

func TestClampByteRange(t *testing.T) {
	for _, tc := range []struct{ a, b, size, start, end int }{
		{math.MinInt, math.MaxInt, 5, 0, 5},
		{math.MaxInt, math.MinInt, 5, 5, 5},
		{2, 4, 5, 2, 4}, {3, 1, 5, 3, 3}, {-1, -2, 5, 0, 0}, {1, 2, 0, 0, 0},
		{0, 5, 5, 0, 5}, {4, 4, 5, 4, 4},
	} {
		if a, b := clampByteRange(tc.a, tc.b, tc.size); a != tc.start || b != tc.end {
			t.Errorf("clampByteRange(%d, %d, %d) = %d, %d, want %d, %d", tc.a, tc.b, tc.size, a, b, tc.start, tc.end)
		}
	}
}

func TestConsumeColumn(t *testing.T) {
	for _, tc := range []struct {
		remaining, width, next int
		exact                  bool
	}{
		{1, 1, 0, true}, {2, 2, 0, true}, {1, 2, 0, false}, {3, 2, 1, true},
		{math.MaxInt, 1, math.MaxInt - 1, true},
	} {
		if next, exact := consumeColumn(tc.remaining, tc.width); next != tc.next || exact != tc.exact {
			t.Errorf("consumeColumn(%d, %d) = %d, %t, want %d, %t", tc.remaining, tc.width, next, exact, tc.next, tc.exact)
		}
	}
}
