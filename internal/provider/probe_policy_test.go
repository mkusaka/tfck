package provider

import "testing"

func TestShouldWarnProbe(t *testing.T) {
	for flags := range 32 {
		baselineRejected := flags&1 != 0
		baselineIncomplete := flags&2 != 0
		probeIncomplete := flags&4 != 0
		probeRejected := flags&8 != 0
		cancelled := flags&16 != 0
		if got, want := shouldWarnProbe(baselineRejected, baselineIncomplete, probeIncomplete, probeRejected, cancelled), flags == 8; got != want {
			t.Errorf("flags %05b: got %v, want %v", flags, got, want)
		}
	}
}
