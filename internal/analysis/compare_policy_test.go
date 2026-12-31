package analysis

import "testing"

func TestExpansionLosesInstances(t *testing.T) {
	modes := []string{"", "count", "for_each"}
	for i, from := range modes {
		for j, to := range modes {
			if got, want := expansionLosesInstances(from, to), i != j && (i == 2 || j == 2); got != want {
				t.Fatal(from, to, got)
			}
		}
	}
}
