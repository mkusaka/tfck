package provider

import "testing"

func TestRange(t *testing.T) {
	for _, n := range []int64{-1, 0, 1, 899, 900, 901} {
		if inRange(n, 0, 900) != (0 <= n && n <= 900) {
			t.Fatalf("incorrect classification at %d", n)
		}
	}
}

// Enumerate every possible concretization of each partially known count.
func TestCardinality(t *testing.T) {
	for low := 0; low <= 10; low++ {
		for high := low; high <= 10; high++ {
			for _, exact := range []bool{false, true} {
				ok, invalid := false, false
				for n := low; n <= high; n++ {
					if n == 1 || (!exact && n > 0) {
						ok = true
					} else {
						invalid = true
					}
				}
				bad, maybe := cardinality(low, high, exact)
				if bad == ok || maybe != (ok && invalid) {
					t.Fatalf("interval [%d,%d] exact=%t", low, high, exact)
				}
			}
		}
	}
}
