package provider

import "testing"

func TestCacheEntryMatches(t *testing.T) {
	const address, version, hash = "registry.example/test/sample", "1.2.3", "h1:locked"
	for _, tc := range []struct {
		name, source, version, hash string
		format                      int
		want                        bool
	}{
		{"match", address, version, hash, schemaCacheFormat, true},
		{"address", "registry.example/test/other", version, hash, schemaCacheFormat, false},
		{"version", address, "1.2.4", hash, schemaCacheFormat, false},
		{"hash", address, version, "h1:other", schemaCacheFormat, false},
		{"format", address, version, hash, schemaCacheFormat + 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := cacheEntryMatches(address, version, hash, tc.source, tc.version, tc.hash, tc.format); got != tc.want {
				t.Fatalf("match = %t, want %t", got, tc.want)
			}
		})
	}
}
