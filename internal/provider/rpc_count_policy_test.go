package provider

import "testing"

func TestRPCCountFinding(t *testing.T) {
	for _, tc := range []struct {
		name                                                           string
		unlocated, exact, descendant, attributeEnd, deferred, possible bool
	}{
		{"ordinary", false, false, false, true, false, false},
		{"unlocated", true, false, false, false, true, false},
		{"unusable attribute location", true, false, false, true, true, false},
		{"collection", false, true, false, true, true, false},
		{"selected element", false, true, false, false, false, true},
		{"element field", false, false, true, true, false, true},
		{"nested collection", false, true, true, true, true, true},
	} {
		for _, level := range []string{"error", "warning", "deferred"} {
			want := level
			if level == "error" && tc.deferred {
				want = "deferred"
			}
			got, possible := rpcCountFinding(level, tc.unlocated, tc.exact, tc.descendant, tc.attributeEnd)
			if got != want || possible != tc.possible {
				t.Errorf("%s/%s: got %s/%t, want %s/%t", tc.name, level, got, possible, want, tc.possible)
			}
		}
	}
}
