package crosscheck

import (
	"fmt"
	"maps"
	"math/rand"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

func diffRender(files diffFiles) string {
	var s strings.Builder
	for _, file := range slices.Sorted(maps.Keys(files)) {
		fmt.Fprintf(&s, "--- %s ---\n%s\n", file, strings.TrimSpace(files[file]))
	}
	return s.String()
}

// The deletion pass reaches a fixed point (including nested arguments and
// blocks). Keep the same oracle disagreement, not just any failing plan.
func diffShrink(files diffFiles, stays func(diffFiles) bool) diffFiles {
	for {
		changed := false
		for _, file := range slices.Sorted(maps.Keys(files)) {
			trial := maps.Clone(files)
			delete(trial, file)
			if len(trial) > 0 && stays(trial) {
				files, changed = trial, true
				break
			}
			src := files[file]
			var ranges []hcl.Range
			var walk func(hclsyntax.Blocks)
			walk = func(blocks hclsyntax.Blocks) {
				for _, b := range blocks {
					ranges = append(ranges, b.Range())
					for _, a := range b.Body.Attributes {
						ranges = append(ranges, a.Range())
					}
					walk(b.Body.Blocks)
				}
			}
			walk(diffBlocks(src, file))
			slices.SortFunc(ranges, func(a, b hcl.Range) int {
				if a.Start.Byte != b.Start.Byte {
					return a.Start.Byte - b.Start.Byte
				}
				return b.End.Byte - a.End.Byte
			})
			for _, r := range ranges {
				trial[file] = src[:r.Start.Byte] + src[r.End.Byte:]
				if stays(trial) {
					files, changed = trial, true
					break
				}
			}
			if changed {
				break
			}
		}
		if !changed {
			return files
		}
	}
}

// diffLimits are errors that only Terraform can find, by its summary.
var diffLimits = map[string]string{
	"Failed to write plan file": "Terraform cannot store an infinite number",
	"Zero assert blocks":        "it follows from another error in the only assert block, which tfck reports",
	"Test assertion failed":     "it can depend on outputs of an earlier run, which exist after apply",
}

// Waivers are keyed by both the disagreement and the complete minimized files.
var diffOpen = map[string]string{}

type diffRun struct {
	diffOracle
	seen     map[string]bool
	misses   map[string]int
	isolated map[string]bool
}

func (r diffRun) batch(seed int64, cases []diffFiles, testFiles bool) {
	files := diffFiles{}
	if testFiles {
		files["main.tf"] = diffTestRoot
	}
	owners := map[string]int{}
	for i, src := range cases {
		prefix := "c"
		if len(cases) > 1 {
			prefix = fmt.Sprintf("c%d", i)
		}
		for name, text := range diffName(src, prefix) {
			if _, exists := files[name]; exists {
				r.t.Fatalf("duplicate batch file %s", name)
			}
			files[name], owners[name] = text, i
		}
	}
	issues, planned := r.observe(files, testFiles)
	bad := map[int]bool{}
	for _, issue := range issues {
		if i, ok := owners[issue.file]; ok {
			bad[i] = true
		}
	}
	if !planned && len(cases) > 1 {
		// A failed plan cannot certify values in unrelated cases, where some
		// diagnostics also may not have been evaluated yet.
		mid := len(cases) / 2
		r.batch(seed, cases[:mid], testFiles)
		r.batch(seed, cases[mid:], testFiles)
		return
	}
	for i, src := range cases {
		if !bad[i] && len(cases) > 1 {
			continue
		}
		isolated := diffName(src, "c")
		if testFiles {
			isolated["main.tf"] = diffTestRoot
		}
		input := diffRender(isolated)
		if r.isolated[input] {
			continue
		}
		if len(r.isolated) > 4096 {
			clear(r.isolated)
		}
		r.isolated[input] = true
		found := issues
		if len(cases) > 1 {
			found, _ = r.observe(isolated, testFiles)
		}
		cache := map[string][]diffIssue{input: found}
		for _, issue := range found {
			if issue.miss {
				r.misses[issue.key]++
			}
			// One witness per missed Terraform diagnostic is enough; misses do not fail the test.
			if issue.miss && r.seen[issue.key] {
				continue
			}
			find := func(candidate diffFiles) (diffIssue, bool) {
				key := diffRender(candidate)
				observed, cached := cache[key]
				if !cached {
					observed, _ = r.observe(candidate, testFiles)
					cache[key] = observed
				}
				for _, f := range observed {
					if f.key == issue.key {
						return f, true
					}
				}
				return diffIssue{}, false
			}
			minimal := diffShrink(isolated, func(candidate diffFiles) bool { _, ok := find(candidate); return ok })
			f, _ := find(minimal)
			shape := diffRender(minimal)
			key := f.key + "\n" + shape
			if r.seen[key] {
				continue
			}
			r.seen[key] = true
			if f.miss {
				r.seen[f.key] = true
			}
			if why, waived := diffOpen[key]; waived {
				r.t.Logf("open (%s): seed %d: %s\n%s", why, seed, f.message, shape)
				continue
			}
			if f.miss {
				r.t.Logf("miss: seed %d: %s\n%s", seed, f.message, shape)
				continue
			}
			r.t.Errorf("seed %d [%s]: %s\n%s", seed, f.key, f.message, shape)
		}
	}
}

func TestTerraformCrosscheck(t *testing.T) {
	o := diffNewOracle(t)
	r := diffRun{o, map[string]bool{}, map[string]int{}, map[string]bool{}}
	multiplier := 1
	if raw := os.Getenv("TFCK_CROSSCHECK"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			t.Fatalf("TFCK_CROSSCHECK must be a positive integer, got %q", raw)
		}
		multiplier = n
	}
	for i, corpus := range diffCorpus(t) {
		r.batch(-int64(i+1), []diffFiles{corpus}, false)
	}
	for i := range multiplier {
		seed := int64(firstSeed(t)) + int64(4711+i)
		rng := rand.New(rand.NewSource(seed))
		good, mixed := diffGenerated(rng, i)
		r.batch(seed, good, false)
		r.batch(seed, mixed, false)
		var tests []diffFiles
		for range 6 {
			tests = append(tests, diffTestFile(rng))
		}
		r.batch(seed, tests, true)
	}
	for k := range diffLimits {
		delete(r.misses, "miss/"+k)
	}
	if len(r.misses) > 0 {
		t.Error("Terraform reports errors that tfck misses")
		keys := slices.Sorted(maps.Keys(r.misses))
		slices.SortStableFunc(keys, func(a, b string) int { return r.misses[b] - r.misses[a] })
		for _, k := range keys {
			t.Logf("miss frequency %6d  %s", r.misses[k], strings.TrimPrefix(k, "miss/"))
		}
	}
}
