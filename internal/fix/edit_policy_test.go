package fix

import (
	"bytes"
	"math/rand/v2"
	"testing"
)

func TestOverlaps(t *testing.T) {
	for a := range 5 {
		for z := a; z < 5; z++ {
			for b := range 5 {
				for y := b; y < 5; y++ {
					// An edit owns its start, even when it inserts without deleting bytes.
					want := a == b || a <= b && b < z || b <= a && a < y
					if got := overlaps(Span{a, z}, Span{b, y}); got != want {
						t.Errorf("[%d,%d) versus [%d,%d): conflict=%t, want %t", a, z, b, y, got, want)
					}
				}
			}
		}
	}
}

func TestChangesConflict(t *testing.T) {
	rng := rand.New(rand.NewPCG(77, 0))
	generate := func() []change {
		var edits []change
		start := 0
		for range rng.IntN(9) {
			start += rng.IntN(3)
			edits = append(edits, change{Span{start, start + rng.IntN(3)}, ""})
		}
		return edits
	}
	for i := range 512 {
		a, b := generate(), generate()
		want := false
		for _, x := range a {
			for _, y := range b {
				want = want || overlaps(x.Span, y.Span)
			}
		}
		if got := changesConflict(a, b); got != want {
			t.Fatalf("case %d: %v versus %v, conflict=%t, want %t", i, a, b, got, want)
		}
	}
}

func TestKeepGap(t *testing.T) {
	src := []byte(".\x00\r\n😃.")
	prefix := []byte("head")
	if got := keepGap(prefix, src, 1, len(src)-1); !bytes.Equal(got, []byte("head\x00\r\n😃")) {
		t.Fatalf("unmodified prefix and gap must be copied verbatim, got %q", got)
	}
	if got := keepGap(prefix, src, 1, 1); !bytes.Equal(got, prefix) {
		t.Fatal("an empty gap added bytes")
	}
}
