package crosscheck

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/provider"
)

// TestMetaModules writes published modules in another form that means the same.
// They have combinations that nobody thought of when writing the generator.
// TFCK_META_MODULES lists their directories, whose schemas have to be cached.
func TestMetaModules(t *testing.T) {
	dirs := strings.Fields(os.Getenv("TFCK_META_MODULES"))
	if len(dirs) == 0 {
		t.Skip("set TFCK_META_MODULES to directories of modules")
	}
	for _, name := range []string{"parens", "operand", "long", "json", "split", "join", "reverse", "strings", "comments", "locals"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			compared := 0
			for _, dir := range dirs {
				files := metaTree{}
				paths, err := filepath.Glob(filepath.Join(dir, "*.tf"))
				if err != nil {
					t.Fatal(err)
				}
				for _, path := range paths {
					text, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					files[filepath.Base(path)] = string(text)
				}
				if name == "json" && slices.ContainsFunc(slices.Collect(maps.Values(files)), metaQuotedType.MatchString) {
					continue // Terraform accepts type = "list" only in JSON.
				}
				reg, err := provider.Load("", "")
				if err != nil {
					t.Fatal(err)
				}
				view, done := reg.WithCachedSchemas(t.Context(), dir)
				view.WithSource(provider.LockedSourceFacts(t.Context(), dir))
				r := &metaRun{t: t, disk: metaDir(t), edited: metaDir(t), base: metaDir(t), registry: view, cache: new(analysis.SyntaxCache), previous: map[string]metaTree{}}
				in, rel := metaInput{head: files}, metaRelation{name, metaCases}
				var shrunk []string
				for _, d := range r.compare(in, rel) {
					if metaHarmless(d, name, files) || slices.Contains(shrunk, d.kind) {
						continue
					}
					shrunk = append(shrunk, d.kind)
					t.Errorf("%s: %s %s\n%s", dir, d.kind, d.detail, r.shrink(in, rel, d.kind))
				}
				compared++
				done()
			}
			t.Logf("%d modules compared", compared)
		})
	}
}

var (
	metaQuotedType = regexp.MustCompile(`(?m)^\s*type\s*=\s*"(?:string|list|map)"`)
	metaNamed      = regexp.MustCompile(`\((?:[a-z0-9_]+\.)*([a-z0-9_]+)\)`)
)

// metaHarmless leaves out differences that do not concern valid code: what
// stays unchecked, advice, and the place of a finding in JSON.
func metaHarmless(d metaDelta, how string, files metaTree) bool {
	if strings.HasPrefix(d.kind, "position:") || !strings.Contains(d.detail, " error ") && !strings.Contains(d.detail, " warning ") {
		return true
	}
	if how != "json" {
		return false
	}
	if strings.HasPrefix(d.kind, "missing:") {
		return true // JSON does not tell a block from an object, or "map" from map.
	}
	// Terraform takes a block for some arguments, but not in JSON.
	m := metaNamed.FindStringSubmatch(d.detail)
	if d.kind != "new:TFCK-V006" || m == nil {
		return false
	}
	block := regexp.MustCompile(`(?m)^\s*(?:dynamic\s+")?` + m[1] + `"?\s*\{`)
	return slices.ContainsFunc(slices.Collect(maps.Values(files)), block.MatchString)
}
