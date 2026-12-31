package pattern

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// TestSameAsAstGrep requires every match of ast-grep. It compares with results
// recorded from ast-grep 0.51.4 for testdata. Set TFCK_AST_GREP to the
// executable to record them again, and TFCK_AST_GREP_FILES to a directory of
// configurations to compare with those instead.
func TestSameAsAstGrep(t *testing.T) {
	const record = "testdata/astgrep.json"
	bin, dir := os.Getenv("TFCK_AST_GREP"), os.Getenv("TFCK_AST_GREP_FILES")
	recorded := map[string]json.RawMessage{}
	if dir == "" {
		dir = "testdata"
		if bin == "" {
			b, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(b, &recorded); err != nil {
				t.Fatal(err)
			}
		} else {
			defer func() {
				b, err := json.MarshalIndent(recorded, "", " ")
				if err != nil || os.WriteFile(record, append(b, '\n'), 0o644) != nil {
					t.Error("cannot record")
				}
			}()
		}
	}
	total := 0
	for _, pattern := range []string{
		"count = $C", "$A = true", "$A = null", "type = $T", "type = string", "source = $S", "for_each = $F", "$K = var.$V", "$K = var.name", "$K = local.$V", "name = $N",
		"$A = $F($X)", "$A = $F($X, $Y)", "$A = lookup($$$ARGS)", "$A = try($X, $Y)", "$A = [$X]", "$A = [$$$X]", "$A = []", "$A = {}", "$A = $C ? $X : $Y", "count = $C ? 1 : 0",
		"$A = $X == null ? $Y : $X", "$A = $X && $Y", "description = $D", "variable $N { type = $T }", "content { $A = $B }", "$A = each.value.$X", "$A = $X.$Y.$Z", "$A = 1", "$A = \"\"",
		"resource $T $N {}", "resource $T $N { count = $C }", "resource \"aws_instance\" \"web\"", "$A = split(\"/\", $P)", "$A = $X.name", "$A = merge($X)",
	} {
		p, err := Parse(pattern)
		if err != nil {
			t.Errorf("%s: %v", pattern, err)
			continue
		}
		raw := []byte(recorded[pattern])
		if bin != "" {
			raw, _ = exec.Command(bin, "run", "-l", "hcl", "-p", pattern, "--json=compact", dir).Output()
			recorded[pattern] = raw
		}
		var found []struct {
			File, Text string
			Range      struct{ ByteOffset struct{ Start, End int } }
			Meta       struct {
				Single map[string]struct{ Text string }
			} `json:"metaVariables"`
		}
		if err := json.Unmarshal(raw, &found); err != nil {
			t.Fatal(pattern, err)
		}
		describe := func(file string, start, end int, single map[string]string) string {
			var names []string
			for name, text := range single {
				names = append(names, name+"="+text)
			}
			slices.Sort(names)
			return fmt.Sprint(file, ":", start, "-", end, " ", strings.Join(names, ","))
		}
		want, got := map[string]bool{}, map[string]bool{}
		for _, m := range found {
			if !strings.HasSuffix(m.File, ".tf") {
				continue
			}
			single := map[string]string{}
			for name, v := range m.Meta.Single {
				single[name] = v.Text
			}
			want[describe(m.File, m.Range.ByteOffset.Start, m.Range.ByteOffset.End, single)] = true
		}
		_ = filepath.WalkDir(dir, func(path string, e os.DirEntry, err error) error {
			if err != nil || e.IsDir() && strings.HasPrefix(e.Name(), ".") {
				return filepath.SkipDir
			}
			b, _ := os.ReadFile(path)
			f, ds := hclsyntax.ParseConfig(b, path, hcl.InitialPos)
			if !strings.HasSuffix(path, ".tf") || ds.HasErrors() {
				return nil
			}
			for _, m := range p.Find(f.Body.(*hclsyntax.Body), string(b)) {
				single := map[string]string{}
				for name, s := range m.Single {
					single[name] = string(b[s.Start:s.End])
				}
				got[describe(path, m.Start, m.End, single)] = true
			}
			return nil
		})
		total += len(want)
		var missing, extra []string
		for x := range want {
			if !got[x] {
				missing = append(missing, x)
			}
		}
		for x := range got {
			if !want[x] {
				extra = append(extra, x)
			}
		}
		slices.Sort(missing)
		slices.Sort(extra)
		// ast-grep skips lists with a comment or a trailing comma, and parses
		// a && b in a pattern differently from the same text in a file.
		if len(extra) > 0 {
			t.Logf("%s: %d only here %.300q", pattern, len(extra), extra[:min(2, len(extra))])
		}
		if len(missing) > 0 {
			t.Errorf("%s: %d in both, %d only in ast-grep %.500q, %d only here %.500q", pattern, len(want)-len(missing), len(missing), missing[:min(2, len(missing))], len(extra), extra[:min(2, len(extra))])
		}
	}
	t.Log(total, "matches compared")
}
