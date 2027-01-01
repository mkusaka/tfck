package analysis

import (
	"testing"

	"github.com/hashicorp/hcl/v2/hclsyntax"
)

func TestIdentifierAgreesWithParser(t *testing.T) {
	names := []string{"", "é", "aé", "é-1", "a\x80"}
	for a := range 128 {
		names = append(names, string(rune(a)), "é"+string(rune(a)))
		for b := range 128 {
			names = append(names, string([]byte{byte(a), byte(b)}))
		}
	}
	for _, name := range []string{"\xc8\"", "\xe7\x1b[", "a\xff"} {
		if identifier(name) {
			t.Errorf("%q passes as a name", name)
		}
	}
	for _, name := range names {
		if got, want := identifier(name), hclsyntax.ValidIdentifier(name); got != want {
			t.Errorf("identifier(%q) = %v, want %v", name, got, want)
		}
	}
}
