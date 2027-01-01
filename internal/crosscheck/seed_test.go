// Package crosscheck looks for bugs that nobody has thought of. It generates
// configurations and compares tfck with itself on an equivalent one (meta),
// with Terraform (diff), or with what must always hold (crash). A failure
// prints its seed and a configuration reduced to what is needed.
package crosscheck

import (
	"os"
	"strconv"
	"testing"
)

// firstSeed lets long runs look elsewhere each time.
func firstSeed(t *testing.T) uint64 {
	t.Helper()
	text := os.Getenv("TFCK_CROSSCHECK_SEED")
	if text == "" {
		return 0
	}
	n, err := strconv.ParseUint(text, 10, 32)
	if err != nil {
		t.Fatalf("TFCK_CROSSCHECK_SEED must be a number, got %q", text)
	}
	return n
}
