package provider

import "testing"

func TestRPCDetailsAllowed(t *testing.T) {
	for flags := range 4 {
		if rpcDetailsAllowed(flags&1 != 0, flags&2 != 0) != (flags == 0) {
			t.Fatalf("wrong visibility for flags %02b", flags)
		}
	}
}
