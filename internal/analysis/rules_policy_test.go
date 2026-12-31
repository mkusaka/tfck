package analysis

import "testing"

func TestApplyLevel(t *testing.T) {
	for _, tc := range []struct {
		severity, level string
		syntax          bool
		want            string
		hidden          bool
	}{
		{"error", "", false, "error", false},
		{"error", "warning", false, "warning", false},
		{"warning", "error", false, "error", false},
		{"error", "off", false, "error", true},
		{"deferred", "off", false, "deferred", true},
		{"deferred", "error", false, "deferred", false},
		{"deferred", "", false, "deferred", false},
		{"error", "off", true, "error", false},
		{"error", "warning", true, "error", false},
	} {
		if got, hidden := applyLevel(tc.severity, tc.level, tc.syntax); got != tc.want || hidden != tc.hidden {
			t.Fatal(tc, got, hidden)
		}
	}
}
