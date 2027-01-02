package main

import (
	"crypto/sha256"
	"encoding/gob"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/provider"
)

// results keeps reports and repairs for later runs. They are used again if the
// same program with the same options would find the same on the disk.
type results struct {
	dir   string // Empty to neither read nor write.
	fresh bool   // Write only.
	state func() []byte
	trim  sync.Once
	seen  sync.Map // What the analysis of each root looked at, by root.
}

// keptResult is a file of the cache: the report of a root, or the repairs for
// the findings in a module.
type keptResult struct {
	Inputs  [sha256.Size]byte // What does not come through the disk.
	Seen    analysis.Seen
	Report  analysis.Report
	Repairs []keptRepair
}

type keptRepair struct {
	Repair  *analysis.Repair
	Skipped string
}

const keptFor = 30 * 24 * time.Hour

func openResults(fresh bool) *results {
	return &results{dir: provider.ResultsDir(), fresh: fresh, state: sync.OnceValue(func() []byte {
		path, err := os.Executable()
		if err != nil {
			return nil
		}
		info, err := os.Stat(path)
		if err != nil {
			return nil
		}
		// Development builds share a version, so look at the program itself.
		return fmt.Appendf(nil, "%q %d %d %x", path, info.Size(), info.ModTime().UnixNano(), provider.CacheState())
	})}
}

// keptPlace is where a result belongs, and what it has to agree with.
type keptPlace struct {
	path   string // Empty to keep nothing.
	inputs [sha256.Size]byte
}

// place finds the result of some work on a directory. It depends on the
// lockfiles, which select schemas, and the rules of all roots involved.
func (k *results) place(work, dir string, roots []string, other ...any) keptPlace {
	state := k.state()
	if k.dir == "" || state == nil {
		return keptPlace{}
	}
	h := sha256.New()
	h.Write(state)
	for _, root := range roots {
		rules, err := analysis.ReadRules(root)
		if err != nil {
			return keptPlace{}
		}
		lock, err := os.ReadFile(filepath.Join(root, ".terraform.lock.hcl"))
		fmt.Fprintf(h, "\x00%q %q %t %q", root, rules, err != nil, lock)
	}
	fmt.Fprintf(h, "\x00%q", other)
	return keptPlace{filepath.Join(k.dir, fmt.Sprintf("%x.gob", sha256.Sum256(fmt.Appendf(nil, "%s %q", work, dir)))), [sha256.Size]byte(h.Sum(nil))}
}

func (k *results) load(at keptPlace, disk *analysis.Disk) (kept keptResult, ok bool) {
	if at.path == "" || k.fresh {
		return kept, false
	}
	f, err := os.Open(at.path)
	if err != nil {
		return kept, false
	}
	defer f.Close()
	if gob.NewDecoder(f).Decode(&kept) != nil || kept.Inputs != at.inputs || !disk.Same(kept.Seen) {
		return keptResult{}, false
	}
	if info, err := f.Stat(); err == nil && time.Since(info.ModTime()) > 24*time.Hour {
		_ = os.Chtimes(at.path, time.Time{}, time.Now()) // It is in use.
	}
	return kept, true
}

// save keeps a result for the next run. A failure only makes that run slower.
func (k *results) save(at keptPlace, result keptResult) {
	if at.path == "" || os.MkdirAll(k.dir, 0700) != nil {
		return
	}
	k.trim.Do(k.removeOld)
	f, err := os.CreateTemp(k.dir, ".result-*")
	if err != nil {
		return
	}
	defer os.Remove(f.Name())
	result.Inputs = at.inputs
	err = gob.NewEncoder(f).Encode(result)
	if f.Close() == nil && err == nil {
		_ = os.Rename(f.Name(), at.path)
	}
}

func (k *results) removeOld() {
	entries, _ := os.ReadDir(k.dir)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > keptFor {
			_ = os.Remove(filepath.Join(k.dir, e.Name()))
		}
	}
}

func cacheCommand(args []string, _, errOut io.Writer) int {
	if len(args) != 1 || args[0] != "clean" {
		return failure(errOut, "Use tfck cache clean. To check one root again, add --no-cache")
	}
	if dir := provider.ResultsDir(); dir != "" && os.RemoveAll(dir) != nil {
		return failure(errOut, "Cannot remove "+dir)
	}
	return 0
}
