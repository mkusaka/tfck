package provider

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
)

// ResultsDir is where the command keeps results of earlier runs, next to the
// schemas that they depend on. It is empty without a cache directory.
func ResultsDir() string {
	dir := schemaCacheDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "results")
}

// CacheState changes whenever a schema or what the source of a provider says is
// added, replaced or removed.
// ponytail: one digest for all providers, so each tfck init makes all results
// stale. Record the files that an analysis used if that happens too often.
func CacheState() [sha256.Size]byte {
	h := sha256.New()
	for _, pattern := range []string{fmt.Sprintf("format-%d/*.zip", schemaCacheFormat), "replacements/*.json"} {
		paths, _ := filepath.Glob(filepath.Join(schemaCacheDir(), filepath.FromSlash(pattern)))
		for _, path := range paths {
			if info, err := os.Stat(path); err == nil {
				fmt.Fprintf(h, "%q %d %d\n", path, info.Size(), info.ModTime().UnixNano())
			}
		}
	}
	return [sha256.Size]byte(h.Sum(nil))
}
