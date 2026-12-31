// Package testutil provides process-wide test isolation.
package testutil

import (
	"os"
	"strings"
)

// WithSchemaCache keeps each test binary and its subprocesses off the user's
// schema cache and TF_VAR_ inputs.
func WithSchemaCache(run func() int) int {
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(strings.ToUpper(key), "TF_VAR_") {
			if err := os.Unsetenv(key); err != nil {
				panic(err)
			}
		}
	}
	dir, err := os.MkdirTemp("", "tfck-test-schemas-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	if err := os.Setenv("TFCK_CACHE_DIR", dir); err != nil {
		panic(err)
	}
	return run()
}
