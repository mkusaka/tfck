// Package testutil provides process-wide test isolation.
package testutil

import "os"

// WithSchemaCache keeps each test binary and its subprocesses off the user's cache.
func WithSchemaCache(run func() int) int {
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
