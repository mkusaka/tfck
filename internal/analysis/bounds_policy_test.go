package analysis

import (
	"math"
	"testing"
)

func TestAddLengths(t *testing.T) {
	for _, tc := range [][4]int64{{0, 0, 9, 0}, {4, 5, 9, 9}, {5, 5, 9, 9}, {9, 9, 9, 9}, {3, 4, 9, 7}, {math.MaxInt64, 1, math.MaxInt64, math.MaxInt64}, {math.MaxInt64 - 1, 1, math.MaxInt64, math.MaxInt64}} {
		if got := addLengths(tc[0], tc[1], tc[2]); got != tc[3] {
			t.Fatal(tc, got)
		}
	}
}

func TestBoundsOperations(t *testing.T) {
	const size = 5
	in := func(n, lower, upper int) bool { return lower <= n && n <= upper }
	for i := range size * size * size * size {
		al, au, bl, bu := i%size, i/size%size, i/size/size%size, i/size/size/size
		lower, upper := eitherBounds(al, au, bl, bu)
		if lower != min(al, bl) || upper != max(au, bu) {
			t.Fatal("either", al, au, bl, bu, lower, upper)
		}
		if al > au {
			continue
		}
		lower, upper = meetBounds(al, au, bl, bu)
		both := 0
		for n := range size {
			if in(n, al, au) && in(n, bl, bu) {
				both++
				if !in(n, lower, upper) {
					t.Fatal("meet lost a length", al, au, bl, bu)
				}
			}
		}
		if both > 0 && upper-lower+1 != both || both == 0 && (lower != al || upper != au) {
			t.Fatal("meet", al, au, bl, bu, lower, upper)
		}
	}
}

func TestDistinctLower(t *testing.T) {
	for n, want := range []int{0, 1, 1, 1} {
		if got := distinctLower(n); got != want {
			t.Fatal(n, got)
		}
	}
}
