package marks

import "testing"

func TestJoinStatus(t *testing.T) {
	order := []string{"", "deferred", "error"}
	for i, a := range order {
		for j, b := range order {
			if got := joinStatus(a, b); got != order[max(i, j)] {
				t.Errorf("joinStatus(%q, %q) = %q", a, b, got)
			}
		}
	}
}
