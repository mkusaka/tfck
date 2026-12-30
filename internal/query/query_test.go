package query

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/quick"
)

func TestDynamic(t *testing.T) {
	calls := map[string]int{}
	d := New(func(_ context.Context, k string, r Read[string, string]) (string, error) {
		calls[k]++
		switch k {
		case "selected":
			key, e := r("active")
			if e != nil {
				return "", e
			}
			return r(key)
		case "display":
			return r("selected")
		default:
			return r(k)
		}
	}, func(a, b string) bool { return a == b })
	original := d.With(map[string]string{"active": "a", "a": "x", "b": "x"})
	check := func(d *Snapshot[string, string], want string) {
		t.Helper()
		got, e := d.Get(t.Context(), "display")
		if got != want || e != nil {
			t.Fatal(got, e)
		}
	}
	check(original, "x")
	d = original.With(map[string]string{"active": "b"})
	check(d, "x")
	d = d.With(map[string]string{"a": "y"})
	check(d, "x")
	if calls["display"] != 1 || calls["selected"] != 2 {
		t.Fatal(calls)
	}
	d = d.With(map[string]string{"b": "z"})
	check(d, "z")
	check(original, "x")
	if _, e := d.Get(t.Context(), "missing"); !errors.Is(e, ErrCycle) {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, e := d.Get(ctx, "display"); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
}

func TestMatchesFresh(t *testing.T) {
	err := quick.Check(func(changes []uint8) bool {
		d := New(func(_ context.Context, k int, r Read[int, int]) (int, error) {
			n, e := r(k - 1)
			return (n*3 + 1) % 421, e
		}, func(a, b int) bool { return a == b })
		for _, x := range changes {
			n := int(x)
			d = d.With(map[int]int{0: n})
			for range 12 {
				n = (n*3 + 1) % 421
			}
			if got, e := d.Get(t.Context(), 12); e != nil || got != n {
				return false
			}
		}
		return true
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
}
func BenchmarkHit(b *testing.B) {
	d := New(func(_ context.Context, k string, r Read[string, int]) (int, error) { return 1, nil }, func(a, b int) bool { return a == b })
	for i := range 1000 {
		d.Get(b.Context(), fmt.Sprint(i))
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = d.Get(b.Context(), "42")
	}
}
