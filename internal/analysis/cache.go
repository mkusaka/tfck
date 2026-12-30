package analysis

import (
	"crypto/sha256"
	"sync"

	"github.com/hashicorp/hcl/v2"
)

// SyntaxCache is optional and shared by editor snapshots. Reuse syntax only.
// Content equality never implies equal values, inputs or provider metadata.
type SyntaxCache struct {
	mu      sync.Mutex
	entries map[string]parsed
	bytes   int
}
type parsed struct {
	hash        [32]byte
	size        int
	file        *hcl.File
	diagnostics hcl.Diagnostics
}

func (c *SyntaxCache) parse(name string, src []byte, parse func() (*hcl.File, hcl.Diagnostics)) (*hcl.File, hcl.Diagnostics) {
	const maxBytes = 8 << 20
	if c == nil || len(src) > maxBytes {
		return parse()
	}
	digest := sha256.Sum256(src)
	c.mu.Lock()
	entry, found := c.entries[name]
	c.mu.Unlock()
	if found && entry.hash == digest {
		return entry.file, entry.diagnostics
	}
	f, ds := parse()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil || len(c.entries) >= 512 || c.bytes+len(src) > maxBytes {
		c.entries = map[string]parsed{}
		c.bytes = 0
	}
	c.bytes += len(src) - c.entries[name].size
	c.entries[name] = parsed{digest, len(src), f, ds}
	return f, ds
}
