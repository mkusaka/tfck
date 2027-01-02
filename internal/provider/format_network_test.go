package provider

import "testing"

func TestNetworks(t *testing.T) {
	for _, tc := range []struct {
		text     string
		min, max int64
		want     bool
	}{
		{"10.0.0.0/16", 0, 0, true}, {"10.0.1.0/16", 0, 0, false}, {"10.0.0.0", 0, 0, false}, {"2001:DB8::/32", 0, 0, true}, {"2001:db8::1/32", 0, 0, false},
		{"10.0.0.0/16", 16, 28, true}, {"10.0.0.0/8", 16, 28, false}, {"10.0.0.0/29", 16, 28, false}, {"0.0.0.0/0", 0, 0, true},
	} {
		c := Constraint{Kind: "format", Pattern: "CIDR network", Min: tc.min, Max: tc.max}
		if got := c.formatted(tc.text); got != tc.want {
			t.Errorf("%s within %d and %d: %v", tc.text, tc.min, tc.max, got)
		}
	}
}
