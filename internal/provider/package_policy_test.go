package provider

import "testing"

func TestProviderPackageFailure(t *testing.T) {
	for flags := range 16 {
		hasH1, matches, unique, readable := flags&1 != 0, flags&2 != 0, flags&4 != 0, flags&8 != 0
		want := ""
		for _, check := range []struct {
			bit     int
			message string
		}{
			{1, "lockfile has no h1 package hash"},
			{8, "cannot verify installed package"},
			{2, "installed package does not match any locked h1 hash"},
			{4, "installed package does not contain exactly one matching executable"},
		} {
			if flags&check.bit == 0 {
				want = check.message
				break
			}
		}
		if got := providerPackageFailure(hasH1, matches, unique, readable); got != want {
			t.Errorf("flags %04b: got %q, want %q", flags, got, want)
		}
	}
}
