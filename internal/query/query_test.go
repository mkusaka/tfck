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
func TestInvalidation(t *testing.T) {
	calls := map[string]int{}
	fail := errors.New("fail")
	base := New(func(_ context.Context, k string, r Read[string, int]) (int, error) {
		calls[k]++
		switch k {
		case "pick": // reads "c", and through it "b", only while "a" is zero
			a, err := r("a")
			if err != nil || a != 0 {
				return a, err
			}
			return r("c")
		case "c":
			return r("b")
		case "safe": // swallows the error of its dependency
			v, err := r("flaky")
			if err != nil {
				return -1, nil
			}
			return v, nil
		case "flaky":
			if v, err := r("broken"); err != nil || v != 0 {
				return 0, fail
			}
			return 0, nil
		case "copy":
			return r("flaky")
		}
		return 0, nil
	}, func(a, b int) bool { return a == b })
	get := func(s *Snapshot[string, int], k string, want int, wantErr error) {
		t.Helper()
		if got, err := s.Get(t.Context(), k); got != want || !errors.Is(err, wantErr) {
			t.Errorf("%s: got %d, %v", k, got, err)
		}
	}
	s := base.With(map[string]int{"a": 0, "b": 7, "broken": 0})
	if s.With(map[string]int{"a": 0, "b": 7}) != s {
		t.Error("an edit without effect must keep the snapshot")
	}
	get(s, "pick", 7, nil)
	s = s.With(map[string]int{"a": 1, "b": 8})
	before := calls["pick"]
	get(s, "pick", 1, nil)
	if calls["pick"] != before+1 || calls["c"] != 1 {
		t.Error(calls)
	}

	// An error of a dependency is not hidden by the old value.
	get(s, "copy", 0, nil)
	get(s.With(map[string]int{"broken": 1}), "copy", 0, fail)

	// A dependency that failed and now succeeds with the zero value changes its reader.
	bad := base.With(map[string]int{"broken": 1})
	get(bad, "safe", -1, nil)
	get(bad.With(map[string]int{"broken": 0}), "safe", 0, nil)

	// A computed key becomes an input even when the value stays.
	pinned := s.With(map[string]int{"pick": 1}).With(map[string]int{"a": 2})
	get(pinned, "pick", 1, nil)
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

// A reader that recovers from a failed dependency must notice its return.
func TestRecoveredDependency(t *testing.T) {
	failed := errors.New("failed")
	d := New(func(_ context.Context, k string, r Read[string, int]) (int, error) {
		v, err := r("input")
		switch {
		case k == "reader":
			if v, err = r("middle"); err != nil {
				return -1, nil
			}
		case v < 0:
			return 0, failed
		}
		return v, err
	}, func(a, b int) bool { return a == b })
	for _, input := range []int{0, -1, 0} {
		d = d.With(map[string]int{"input": input})
		if got, err := d.Get(t.Context(), "reader"); got != input || err != nil {
			t.Fatalf("input %d: got %d, %v", input, got, err)
		}
	}
}
