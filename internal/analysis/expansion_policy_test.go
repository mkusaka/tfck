package analysis

import "testing"

func TestCountExpansionDecision(t *testing.T) {
	for _, tc := range []struct {
		dep            expansionDependency
		proven         bool
		warn, deferred bool
	}{
		{expansionPlan, false, false, true},
		{expansionPlan, true, false, false},
		{expansionApply, false, true, true},
		{expansionApply, true, true, false},
		{expansionUnknown, false, false, true},
		{expansionUnknown, true, false, true},
	} {
		if warn, deferred := countExpansionDecision(tc.dep, tc.proven); warn != tc.warn || deferred != tc.deferred {
			t.Errorf("dependency %v, proven=%v: got (%v, %v), want (%v, %v)", tc.dep, tc.proven, warn, deferred, tc.warn, tc.deferred)
		}
	}
}

func TestKeysExpansionDecision(t *testing.T) {
	for _, dep := range []expansionDependency{expansionPlan, expansionApply, expansionUnknown} {
		for flags := range 4 {
			warn, deferred := keysExpansionDecision(dep, flags&1 != 0, flags&2 != 0)
			wantWarn := dep == expansionApply
			wantDeferred := dep == expansionUnknown || flags == 0
			if warn != wantWarn || deferred != wantDeferred {
				t.Errorf("dependency %v, flags %02b: got (%v, %v), want (%v, %v)", dep, flags, warn, deferred, wantWarn, wantDeferred)
			}
		}
	}
}
