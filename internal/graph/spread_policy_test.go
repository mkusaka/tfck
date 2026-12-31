package graph

import "testing"

func TestSpread(t *testing.T) {
	for _, tc := range []struct {
		marks, want string
		edges       []Edge
	}{
		{"0001", "1111", []Edge{{0, 1}, {1, 2}, {2, 3}}},
		{"0001", "1111", []Edge{{2, 3}, {1, 2}, {0, 1}}},
		{"1000", "1000", []Edge{{0, 1}, {1, 2}}},
		{"001", "111", []Edge{{0, 1}, {1, 0}, {1, 2}}},
		{"00", "00", []Edge{{0, 1}}},
	} {
		marks := make([]bool, len(tc.marks))
		for i, c := range tc.marks {
			marks[i] = c == '1'
		}
		Spread(marks, tc.edges)
		got := ""
		for _, m := range marks {
			if m {
				got += "1"
			} else {
				got += "0"
			}
		}
		if got != tc.want {
			t.Fatal(tc, got)
		}
	}
}
