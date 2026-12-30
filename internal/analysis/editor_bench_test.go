package analysis

import (
	"fmt"
	"strings"
	"testing"
)

// Measure repeated diagnostics separately from LSP transport and debounce.
// Each iteration changes one of many files and reevaluates dependent locals.
func BenchmarkEditorDiagnostics(b *testing.B) {
	for _, chain := range []bool{false, true} {
		b.Run(fmt.Sprintf("aliases=%t", chain), func(b *testing.B) {
			opt := Options{Root: b.TempDir(), Files: map[string][]byte{}, Cache: new(SyntaxCache)}
			for i := range 100 {
				var src strings.Builder
				src.WriteString("locals {\n")
				for j := range 100 {
					if chain && j > 0 {
						fmt.Fprintf(&src, "item%02d_%02d = local.item%02d_%02d\n", i, j, i, j-1)
					} else {
						fmt.Fprintf(&src, "item%02d_%02d = %d\n", i, j, j)
					}
				}
				src.WriteString("}\n")
				opt.Files[fmt.Sprintf("part%02d.tf", i)] = []byte(src.String())
			}
			first := string(opt.Files["part00.tf"])
			edits := [][]byte{[]byte(first), []byte(strings.Replace(first, " = 0", " = 1", 1))}
			b.ReportAllocs()
			n := 0
			for b.Loop() {
				opt.Files["part00.tf"] = edits[n%2]
				n++
				r, err := Analyze(b.Context(), opt)
				if err != nil || len(r.Diagnostics) > 0 {
					b.Fatal(err, len(r.Diagnostics))
				}
			}
		})
	}
}
