package main

import "testing"

func TestSpreadAffected(t *testing.T) {
	for _, tc := range []struct {
		marks, want string
		calls       []callEdge
	}{
		{"0001", "1111", []callEdge{{0, 1}, {1, 2}, {2, 3}}},
		{"0001", "1111", []callEdge{{2, 3}, {1, 2}, {0, 1}}},
		{"1000", "1000", []callEdge{{0, 1}, {1, 2}}},
		{"001", "111", []callEdge{{0, 1}, {1, 0}, {1, 2}}},
		{"00", "00", []callEdge{{0, 1}}},
	} {
		marks := make([]bool, len(tc.marks))
		for i, c := range tc.marks {
			marks[i] = c == '1'
		}
		spreadAffected(marks, tc.calls)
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
