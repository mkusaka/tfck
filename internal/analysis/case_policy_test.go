package analysis

import "testing"

func TestCaseFinding(t *testing.T) {
	for i := range 32 {
		bit := func(n int) bool { return i>>n&1 == 1 }
		supplied, inputError, condition, definite, known := bit(0), bit(1), bit(2), bit(3), bit(4)
		report, void := caseFinding(supplied, inputError, condition, definite, known)
		wantVoid := inputError && !supplied
		want := !wantVoid && definite && !known && !(condition && !supplied)
		if report != want || void != wantVoid {
			t.Fatal(i, report, void)
		}
	}
}
