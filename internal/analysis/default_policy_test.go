package analysis

import "testing"

func TestDefaultPolicy(t *testing.T) {
	for flags := range 16 {
		supplied, isNull, nullable, hasDefault := flags&1 != 0, flags&2 != 0, flags&4 != 0, flags&8 != 0
		var want bool
		switch {
		case !hasDefault:
		case !supplied:
			want = true
		case !isNull:
		case !nullable:
			want = true
		}
		if useDefault(supplied, isNull, nullable, hasDefault) != want {
			t.Fatalf("supplied=%t null=%t nullable=%t default=%t: want selection=%t", supplied, isNull, nullable, hasDefault, want)
		}
	}
}
