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

func TestConditionalPresence(t *testing.T) {
	for _, values := range [][]bool{{true}, {false}, {true, false}} {
		for low := 0; low <= 3; low++ {
			for high := low; high <= 3; high++ {
				for _, requireSubject := range []bool{false, true} {
					ok, invalid := false, false
					for _, present := range values {
						for peers := low; peers <= high; peers++ {
							if peers == 0 || present == requireSubject {
								ok = true
							} else {
								invalid = true
							}
						}
					}
					always, possible := len(values) == 1 && values[0], len(values) == 2 || values[0]
					bad, maybe := conditionalPresence(always, possible, low, high, requireSubject)
					if bad == ok || maybe != (ok && invalid) {
						t.Fatalf("subject %v peers [%d,%d] require=%t", values, low, high, requireSubject)
					}
				}
			}
		}
	}
}
