package main

import "testing"

func TestReportExit(t *testing.T) {
	for mask := range 64 {
		outputFailed, errors, warnings := mask&1 != 0, mask&2 != 0, mask&4 != 0
		failOnWarning, deferred, requireComplete := mask&8 != 0, mask&16 != 0, mask&32 != 0
		want := 0
		if deferred && requireComplete {
			want = 3
		}
		if errors || warnings && failOnWarning {
			want = 1
		}
		if outputFailed {
			want = 2
		}
		if got := reportExit(outputFailed, errors, warnings, failOnWarning, deferred, requireComplete); got != want {
			t.Errorf("flag mask %06b: status %d, want %d", mask, got, want)
		}
	}
}
