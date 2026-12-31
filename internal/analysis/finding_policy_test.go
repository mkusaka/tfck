package analysis

import (
	"math"
	"testing"
)

func TestFindingCertainty(t *testing.T) {
	for _, level := range []string{"error", "warning", "deferred"} {
		want := [2]string{"definite", "possible"}
		if level == "deferred" {
			want = [2]string{"unknown", "unknown"}
		}
		for i, expected := range want {
			if got := findingCertainty(level, i == 1); got != expected {
				t.Errorf("%s, conditional=%t: %s, want %s", level, i == 1, got, expected)
			}
		}
	}
}

func TestExpansionSlot(t *testing.T) {
	var used int
	for remaining, ok := expansionSlot(3); ok; remaining, ok = expansionSlot(remaining) {
		used++
		if remaining != 3-used || used > 3 {
			t.Fatalf("after %d attempts, %d slots remain", used, remaining)
		}
	}
	if next, ok := expansionSlot(0); next != 0 || ok || used != 3 {
		t.Fatal("exhausted budget must stay exhausted")
	}
	if next, ok := expansionSlot(math.MaxInt); next != math.MaxInt-1 || !ok {
		t.Fatal("a full budget must allow a slot")
	}
}
