package fix

import (
	"context"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/mkusaka/tfck/internal/analysis"
)

// randomEdits returns sorted edits that never touch each other.
func randomEdits(rng *rand.Rand, n int) []change {
	var edits []change
	for start := rng.IntN(4); start <= n; {
		end := min(n, start+rng.IntN(4))
		text := "XYZ"[:rng.IntN(4)]
		if end > start || text != "" {
			edits = append(edits, change{Span{start, end}, text})
		}
		start = end + 1 + rng.IntN(4)
	}
	return edits
}

func TestProjectMatchesByteOrigins(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for range 300 {
		src := []byte("abcdefghijklmnop"[:rng.IntN(17)])
		edits := randomEdits(rng, len(src))
		got := apply(src, edits)
		// origin is the source offset of each patched byte, -1 for inserted ones.
		var origin []int
		var starts, ends []int // replaced regions of the patched text
		at := 0
		for _, e := range edits {
			for ; at < e.Start; at++ {
				origin = append(origin, at)
			}
			starts = append(starts, len(origin))
			for range e.text {
				origin = append(origin, -1)
			}
			ends = append(ends, len(origin))
			at = e.End
		}
		for ; at < len(src); at++ {
			origin = append(origin, at)
		}
		// back maps a boundary; a span never takes in text deleted at its edges.
		back := func(x int, end bool) (int, bool) {
			delta := 0
			for i, e := range edits {
				switch a, z := starts[i], ends[i]; {
				case x > a && x < z:
					return 0, false
				case a == z && x == a && end:
					return e.Start, true
				case x >= z:
					delta = e.End - z
				case x == a:
					return e.Start, true
				}
			}
			return x + delta, true
		}
		for a := 0; a <= len(got); a++ {
			for b := a; b <= len(got); b++ {
				s := Span{a, b}
				first, ok1 := back(a, false)
				last, ok2 := back(b, a != b)
				mapped, ok := project(s, edits, false)
				if ok != (ok1 && ok2) || ok && mapped != (Span{first, last}) {
					t.Fatalf("project(%v) of %q %v: %v %v, want %d:%d %v", s, src, edits, mapped, ok, first, last, ok1 && ok2)
				}
				if a == b {
					continue
				}
				untouched := !slices.Contains(starts, a)
				for i := a; i < b; i++ {
					untouched = untouched && origin[i] >= 0 && (i == a || origin[i] == origin[i-1]+1)
				}
				mapped, ok = project(s, edits, true)
				if ok != untouched || ok && string(src[mapped.Start:mapped.End]) != string(got[a:b]) {
					t.Fatalf("unchanged project(%v) of %q %v: %v %v, want %v", s, src, edits, mapped, ok, untouched)
				}
			}
		}
	}
}

// applyDiff applies a one-file unified diff and checks its headers and context.
func applyDiff(t *testing.T, src, diff string) string {
	t.Helper()
	var body []string
	for _, line := range splitLines(diff) {
		if strings.HasPrefix(line, "\\") {
			body[len(body)-1] = strings.TrimSuffix(body[len(body)-1], "\n")
			continue
		}
		body = append(body, line)
	}
	if len(body) < 3 || body[0] != "--- a/main.tf\n" || body[1] != "+++ b/main.tf\n" {
		t.Fatalf("no file header: %q", diff)
	}
	old := splitLines(src)
	var out []string
	pos := 0
	for i := 2; i < len(body); {
		fields := strings.FieldsFunc(body[i], func(r rune) bool { return strings.ContainsRune("@-+, \n", r) })
		if len(fields) != 4 {
			t.Fatalf("no hunk header: %q", body[i])
		}
		var n [4]int
		for j, f := range fields {
			n[j], _ = strconv.Atoi(f)
		}
		// A range with no lines names the line before it.
		first := n[0] - min(1, n[1])
		if first < pos || first == pos && i > 2 {
			t.Fatalf("hunks overlap or touch: %q", diff)
		}
		out = append(out, old[pos:first]...)
		pos = first
		if want := len(out) + min(1, n[3]); n[2] != want {
			t.Fatalf("new start %d, want %d: %q", n[2], want, diff)
		}
		var marks strings.Builder
		oldCount, newCount := 0, 0
		for i++; i < len(body) && !strings.HasPrefix(body[i], "@@"); i++ {
			kind, line := body[i][0], body[i][1:]
			marks.WriteByte(kind)
			if kind != '+' {
				if pos >= len(old) || old[pos] != line {
					t.Fatalf("line %d is not %q: %q", pos, line, diff)
				}
				pos, oldCount = pos+1, oldCount+1
			}
			if kind != '-' {
				out, newCount = append(out, line), newCount+1
			}
		}
		if oldCount != n[1] || newCount != n[3] {
			t.Fatalf("counts %d,%d do not match the header: %q", oldCount, newCount, diff)
		}
		m := marks.String()
		lead, trail := len(m)-len(strings.TrimLeft(m, " ")), len(m)-len(strings.TrimRight(m, " "))
		if lead != min(3, first+lead) || trail != min(3, len(old)-pos+trail) {
			t.Fatalf("context %d and %d: %q", lead, trail, diff)
		}
	}
	return strings.Join(append(out, old[pos:]...), "")
}

func TestDiffApplies(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	random := func(n int) string {
		var b strings.Builder
		for range n {
			b.WriteString([]string{"a", "b", "c\r", "\n", "\n", "\n"}[rng.IntN(6)])
		}
		return b.String()
	}
	for range 3000 {
		src := random(rng.IntN(60))
		var edits []change
		for start := rng.IntN(20); start <= len(src); start += 1 + rng.IntN(30) {
			end := min(len(src), start+rng.IntN(6))
			edits = append(edits, change{Span{start, end}, random(rng.IntN(6))})
			start = end
		}
		want := string(apply([]byte(src), edits))
		lines, changes := lineChanges([]byte(src), edits)
		for _, c := range changes {
			// A line that stays as it was is not shown as changed.
			if len(c.new) != 0 && c.first != c.end && (c.new[0] == lines[c.first] || c.new[len(c.new)-1] == lines[c.end-1]) {
				t.Fatalf("%q %v: unchanged line in %v", src, edits, c)
			}
		}
		r := Result{original: map[string][]byte{"main.tf": []byte(src)}, changes: map[string][]change{"main.tf": edits}}
		var out strings.Builder
		if err := r.Diff(&out, func(s string) string { return s }); err != nil {
			t.Fatal(err)
		}
		if want == src {
			if out.Len() != 0 {
				t.Fatalf("diff of no change: %q %v: %q", src, edits, out.String())
			}
		} else if got := applyDiff(t, src, out.String()); got != want {
			t.Fatalf("%q %v: got %q, want %q, diff %q", src, edits, got, want, out.String())
		}
	}

	// Lines that an edit leaves as they were are not part of the diff.
	r := Result{
		original: map[string][]byte{"b c.tf": []byte("a\n"), "a.tf": []byte("x\ny\n")},
		changes:  map[string][]change{"b c.tf": {{Span{0, 1}, "b"}}, "a.tf": {{Span{0, 4}, "x\nz\n"}}},
	}
	var out strings.Builder
	display := func(s string) string { return "d/" + s }
	const want = "--- a/d/a.tf\n+++ b/d/a.tf\n@@ -1,2 +1,2 @@\n x\n-y\n+z\n" +
		"--- a/d/b c.tf\t\n+++ b/d/b c.tf\t\n@@ -1,1 +1,1 @@\n-a\n+b\n"
	if err := r.Diff(&out, display); err != nil || out.String() != want {
		t.Fatalf("%v: %q", err, out.String())
	}
	reader, writer := io.Pipe()
	reader.Close()
	if err := r.Diff(writer, display); err == nil {
		t.Fatal("ignored a write error")
	}
}

func TestPositions(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	for range 200 {
		var b strings.Builder
		for range rng.IntN(30) {
			b.WriteString([]string{"a", "é", "😀", "\r", "\n"}[rng.IntN(5)])
		}
		src := b.String()
		p := positions([]byte(src))
		line, column := 1, 1
		for i, c := range src + "." {
			if l, col := p.position(i); l != line || col != column {
				t.Fatalf("position(%d) of %q: %d:%d, want %d:%d", i, src, l, col, line, column)
			}
			if got, ok := p.offset(line, column); !ok || got != i {
				t.Fatalf("offset(%d, %d) of %q: %d %v, want %d", line, column, src, got, ok, i)
			}
			if c == '\n' || i == len(src) {
				if got, ok := p.offset(line, column+1); ok {
					t.Fatalf("offset past line %d of %q: %d", line, src, got)
				}
			}
			column++
			if c == '\n' {
				line, column = line+1, 1
			}
		}
		last := line
		if strings.HasSuffix(src, "\n") {
			last = strings.Count(src, "\n") + 1
		}
		for _, bad := range [][2]int{{0, 1}, {last + 1, 1}, {1, 0}, {-1, 1}} {
			if got, ok := p.offset(bad[0], bad[1]); ok {
				t.Fatalf("offset%v of %q: %d", bad, src, got)
			}
		}
		end, endColumn := p.position(utf8.RuneCountInString(src) * 5)
		if l, c := p.position(len(src)); l != end || c != endColumn {
			t.Fatal("position past the end of", src)
		}
		if l, c := p.position(-1); l != 1 || c != 1 {
			t.Fatal("position before the start of", src)
		}
	}
	p := positions([]byte("abc\n"))
	at := func(line, column, endLine, endColumn int) analysis.Location {
		return analysis.Location{Line: line, Column: column, EndLine: endLine, EndColumn: endColumn}
	}
	for r, want := range map[analysis.Location]bool{
		at(1, 2, 1, 2): true, at(1, 1, 2, 1): true, at(1, 3, 1, 2): false,
		at(0, 1, 1, 2): false, at(1, 2, 3, 1): false,
	} {
		if s, ok := p.span(r); ok != want {
			t.Error(r, s, ok)
		}
	}
}

func TestConfigPaths(t *testing.T) {
	for name, want := range map[string]bool{
		"main.tf": true, "a/b.tf": true, "main.tf.json": true, "a b.tf": true,
		"main.tfvars": false, "main.json": false, "/a.tf": false, "../a.tf": false, "a/../b.tf": false,
		"a\\b.tf": false, "c:a.tf": false, "a\nb.tf": false, ".terraform/a.tf": false, "a/.terraform/b.tf": false,
	} {
		if got := configPath(name); got != want {
			t.Errorf("configPath(%q) = %v", name, got)
		}
	}
	if got := configTail("../../a/../b.tf"); got != "a/../b.tf" {
		t.Error(got)
	}
}

func TestWriteRefusals(t *testing.T) {
	const old = "nmae\n"
	for name, c := range map[string]struct {
		file, want string
		prepare    func(root string) error
	}{
		"json":        {"b.tf.json", "non-Terraform", nil},
		"outside":     {"../b.tf", "non-Terraform", nil},
		"missing":     {"b.tf", "not a regular file", nil},
		"directory":   {"b.tf", "not a regular file", func(root string) error { return os.Mkdir(filepath.Join(root, "b.tf"), 0o700) }},
		"stale":       {"b.tf", "source changed", func(root string) error { return os.WriteFile(filepath.Join(root, "b.tf"), []byte("new\n"), 0o600) }},
		"file parent": {"m/b.tf", "non-directory", func(root string) error { return os.WriteFile(filepath.Join(root, "m"), nil, 0o600) }},
		"linked parent": {"m/b.tf", "symlink", func(root string) error {
			if err := os.Mkdir(filepath.Join(root, "real"), 0o700); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(root, "real", "b.tf"), []byte(old), 0o600); err != nil {
				return err
			}
			return os.Symlink("real", filepath.Join(root, "m"))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "a.tf"), []byte(old), 0o600); err != nil {
				t.Fatal(err)
			}
			if c.prepare != nil {
				if err := c.prepare(root); err != nil {
					t.Skip(err)
				}
			}
			r := Result{original: map[string][]byte{}, changes: map[string][]change{}}
			for _, file := range []string{"a.tf", c.file} {
				r.original[file], r.changes[file] = []byte(old), []change{{Span{0, 4}, "name"}}
			}
			if err := r.Write(t.Context(), root); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatal(err)
			}
			// One refused file leaves every file as it was.
			if got, err := os.ReadFile(filepath.Join(root, "a.tf")); err != nil || string(got) != old {
				t.Fatalf("%q %v", got, err)
			}
		})
	}

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "m", "n"), 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "m", "n", "a.tf")
	if err := os.WriteFile(file, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	r := Result{original: map[string][]byte{"m/n/a.tf": []byte(old)}, changes: map[string][]change{"m/n/a.tf": {{Span{0, 4}, "name"}}}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := r.Write(ctx, root); err != context.Canceled {
		t.Fatal(err)
	}
	if err := r.Write(t.Context(), filepath.Join(root, "none")); err == nil {
		t.Fatal("wrote below a missing root")
	}
	if err := (Result{}).Write(ctx, filepath.Join(root, "none")); err != nil {
		t.Fatal(err)
	}
	if err := r.Write(t.Context(), root); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != "name\n" {
		t.Fatalf("%q %v", got, err)
	}
	if entries, err := os.ReadDir(filepath.Dir(file)); err != nil || len(entries) != 1 {
		t.Fatal(entries, err)
	}
}

func TestSafeNames(t *testing.T) {
	d := func(code, severity string) analysis.Diagnostic {
		return analysis.Diagnostic{Code: code, Severity: severity, Suggestion: "name"}
	}
	for _, code := range []string{"TFCK_HIDDEN_ATTRIBUTE", "TFCK_EXTRA", "TFCK_EXPRESSION", "TFCK_REFERENCE", "TFCK-V001", "TFCK_ARGUMENT", "TFCK_BLOCK", "TFCK_COMPARE"} {
		anyway := code == "TFCK_HIDDEN_ATTRIBUTE" || code == "TFCK_EXTRA"
		if safeName(d(code, "error")) != (code != "TFCK_COMPARE") || safeName(d(code, "warning")) != anyway {
			t.Error(code)
		}
		x := d(code, "error")
		x.AmbiguousSuggestion = true
		y := d(code, "error")
		y.Suggestion = ""
		if safeName(x) || safeName(y) {
			t.Error(code, "without one suggestion")
		}
	}
}

func TestOverlapOrder(t *testing.T) {
	one := func(file string, spans ...Span) *repair {
		r := &repair{file: file, findings: []finding{{diagnostic: analysis.Diagnostic{Code: "TFCK_EXTRA"}}}}
		for _, s := range spans {
			r.changes = append(r.changes, change{s, "x"})
		}
		return r
	}
	for _, c := range []struct {
		name  string
		given []*repair
		keep  []int
	}{
		{"unsorted", []*repair{one("a.tf", Span{10, 12}), one("a.tf", Span{0, 7}), one("a.tf", Span{4, 8})}, []int{0}},
		{"insertion and replacement", []*repair{one("a.tf", Span{5, 5}), one("a.tf", Span{5, 6})}, nil},
		{"later splice", []*repair{one("a.tf", Span{0, 1}, Span{20, 21}), one("a.tf", Span{2, 3}), one("a.tf", Span{20, 22})}, []int{1}},
		{"touching", []*repair{one("a.tf", Span{0, 4}), one("a.tf", Span{4, 5})}, []int{0, 1}},
		{"other file", []*repair{one("a.tf", Span{0, 4}), one("b.tf", Span{0, 4})}, []int{0, 1}},
	} {
		var want []*repair
		for _, i := range c.keep {
			want = append(want, c.given[i])
		}
		if got := withoutConflicts(slices.Clone(c.given), nil); !slices.Equal(got, want) {
			t.Error(c.name, got)
		}
	}
}

func TestCollect(t *testing.T) {
	const src = "x = a.nmae\ny = a.nme\n"
	diagnostic := func(file string, line int, code string) analysis.Diagnostic {
		end := []int{11, 10}[line-1]
		return analysis.Diagnostic{Code: code, Severity: "error", Suggestion: "name", Range: analysis.Location{File: file, Line: line, Column: 7, EndLine: line, EndColumn: end}}
	}
	files := []string{"main.tf", "main.tf.json", "vars.tf", "skipped.tf", "unloaded/a.tf", "../other/a.tf"}
	report := analysis.Report{Sources: map[string][]byte{}, LocalDirs: map[string]bool{".": true, filepath.FromSlash("../other"): true}}
	for _, file := range files {
		report.Sources[file] = []byte(src)
		report.Diagnostics = append(report.Diagnostics, diagnostic(file, 1, "TFCK_EXPRESSION"))
	}
	empty := diagnostic("main.tf", 1, "TFCK_EXPRESSION")
	empty.Range.EndColumn = empty.Range.Column
	invalid := diagnostic("main.tf", 1, "TFCK_EXPRESSION")
	// Only the start is outside the file; the rest of the range covers the name x.
	invalid.Range = analysis.Location{File: "main.tf", Line: 9, Column: 1, EndLine: 1, EndColumn: 2}
	report.Diagnostics = append(report.Diagnostics,
		diagnostic("main.tf", 2, "TFCK_EXPRESSION"), diagnostic("main.tf", 1, "TFCK_EXPRESSION"),
		diagnostic("main.tf", 1, "TFCK_COERCE"), diagnostic("../other/a.tf", 1, "TFCK_EXPRESSION"), empty, invalid)
	skip := func(d analysis.Diagnostic) bool { return d.Range.File == "skipped.tf" }
	inputs := map[string]bool{"vars.tf": true}
	for _, notes := range []*skipNotes{nil, {stderr: new(strings.Builder)}} {
		got, err := collect(t.Context(), report, false, inputs, skip, notes)
		if err != nil {
			t.Fatal(err)
		}
		// The same edit asked for twice is one repair with two findings.
		if len(got) != 2 || got[0].file != "main.tf" || got[1].file != "main.tf" || got[0].safety != "safe" || len(got[0].findings)+len(got[1].findings) != 3 {
			t.Fatal(got)
		}
		for _, r := range got {
			if out := string(apply(r.source, r.changes)); strings.Count(out, "a.name") != 1 {
				t.Errorf("%q", out)
			}
		}
		if notes != nil {
			want := "../other/a.tf:1:7 [TFCK_EXPRESSION] skipped fix: outside the selected places; add \"../other\"\n"
			if got := notes.stderr.(*strings.Builder).String(); got != want {
				t.Errorf("%q", got)
			}
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := collect(ctx, report, false, inputs, skip, nil); err != context.Canceled {
		t.Error(err)
	}
}

// Whatever mix of edits it gets, verify keeps only repairs that work, and
// says why it dropped each of the others.
func TestVerifyKeepsGoodRepairs(t *testing.T) {
	// Each kind rewrites the misspelled name: only the first repairs it.
	kinds := []string{"name", "wrong", "nmae) + local.none.a + (1"}
	rng := rand.New(rand.NewPCG(7, 8))
	sizes := []int{1, 2, 3, 5, 6, 8, 30}
	for i := range 7 {
		n := sizes[i%len(sizes)]
		src := "locals { item = { name = 1 } }\n" + strings.Repeat("locals { v_ = local.item.nmae }\n", n)
		for j := range n {
			src = strings.Replace(src, "v_ ", "v"+strconv.Itoa(j)+" ", 1)
		}
		opt := analysis.Options{Root: t.TempDir(), Files: map[string][]byte{"main.tf": []byte(src)}, FixSources: true}
		before, err := analysis.Analyze(t.Context(), opt)
		if err != nil || len(before.Diagnostics) != n {
			t.Fatal(before.Diagnostics, err)
		}
		var batch []*repair
		good := map[*repair]bool{}
		at := 0
		for _, d := range before.Diagnostics {
			at = strings.Index(src[at:], "nmae") + at
			kind := 0
			if n == 30 || rng.IntN(2) == 0 {
				kind = 1 + rng.IntN(2)
			}
			r := &repair{file: "main.tf", source: []byte(src), changes: []change{{Span{at, at + 4}, kinds[kind]}}, findings: []finding{{diagnostic: d}}}
			batch, good[r] = append(batch, r), kind == 0
			at += 4
		}
		var stderr strings.Builder
		kept, after, files, err := verify(t.Context(), opt, before, batch, &skipNotes{stderr: &stderr}, nil)
		if err != nil {
			t.Fatal(err)
		}
		var changes []change
		for _, r := range batch {
			if slices.Contains(kept, r) {
				changes = append(changes, r.changes...)
				if !good[r] {
					t.Fatal("kept a repair that does not work", r.changes)
				}
			} else if n != 30 && good[r] {
				t.Fatal("dropped a good repair:", stderr.String())
			}
		}
		if got := string(files["main.tf"]); got != string(apply([]byte(src), changes)) || len(after.Diagnostics) != n-len(kept) {
			t.Fatal("result does not match the kept repairs:", got, after.Diagnostics)
		}
		if strings.Count(stderr.String(), "skipped fix: ") != n-len(kept) {
			t.Fatalf("%d of %d kept: %s", len(kept), n, stderr.String())
		}
		if n == 30 && !strings.Contains(stderr.String(), "verification limit reached") {
			t.Fatal("no limit on trials:", stderr.String())
		}
	}
}

func TestVerifyRejectsNewDuplicateKey(t *testing.T) {
	const src = "locals { item = { name = 1, nmae = 2 } }\n"
	opt := analysis.Options{Root: t.TempDir(), Files: map[string][]byte{"main.tf": []byte(src)}, FixSources: true}
	before, err := analysis.Analyze(t.Context(), opt)
	if err != nil || len(before.Diagnostics) != 0 {
		t.Fatal(before.Diagnostics, err)
	}
	at := strings.Index(src, "nmae")
	r := &repair{file: "main.tf", source: []byte(src), changes: []change{{Span{at, at + 4}, "name"}}, findings: []finding{{}}}
	var stderr strings.Builder
	kept, _, _, err := verify(t.Context(), opt, before, []*repair{r}, &skipNotes{stderr: &stderr}, nil)
	if err != nil || len(kept) != 0 || !strings.Contains(stderr.String(), "verification found a new error or duplicate key at main.tf:1:") {
		t.Fatal(kept, err, stderr.String())
	}
}

// A rejected edit is blamed for an error only if the others do not show it too.
func TestRejectionReason(t *testing.T) {
	at := func(line int) analysis.Location { return analysis.Location{File: "a.tf", Line: line, Column: 2} }
	d := analysis.Diagnostic{Code: "C", Address: "local.a", Message: "m", Range: at(1)}
	same := func(r analysis.Location) (analysis.Location, bool) { return r, true }
	lost := func(r analysis.Location) (analysis.Location, bool) { return r, false }
	with := func(back func(analysis.Location) (analysis.Location, bool), edit func(*analysis.Diagnostic)) verification {
		other := d
		edit(&other)
		return verification{newErrors: []analysis.Diagnostic{other}, back: back}
	}
	keep := func(*analysis.Diagnostic) {}
	const remains = "verification still found the diagnostic"
	if got := with(same, keep).reason(with(same, keep)); got != remains {
		t.Error(got)
	}
	for name, without := range map[string]verification{
		"nothing":  {back: same},
		"unmapped": with(lost, keep),
		"code":     with(same, func(d *analysis.Diagnostic) { d.Code = "D" }),
		"address":  with(same, func(d *analysis.Diagnostic) { d.Address = "local.b" }),
		"message":  with(same, func(d *analysis.Diagnostic) { d.Message = "n" }),
		"place":    with(same, func(d *analysis.Diagnostic) { d.Range = at(2) }),
	} {
		if got := with(same, keep).reason(without); got != "verification found a new error or duplicate key at a.tf:1:2 [C]" {
			t.Error(name, got)
		}
		if got := with(lost, keep).reason(with(same, keep)); got == remains {
			t.Error("blamed nothing for an error at an unknown place")
		}
	}
}

func planFiles(t *testing.T, files map[string]string) analysis.Options {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return analysis.Options{Root: root}
}

func TestPlanRounds(t *testing.T) {
	// The typo on the third line shows only once the one below it is repaired,
	// and the lookup only once the local has a type.
	const src = "locals { item = { name = 1 } }\n\noutput \"o\" { value = [lookup(local.y, \"nmae\", 2)] }\nlocals { y = local.itme }\n"
	for _, c := range []struct {
		once  bool
		lines []int
	}{{false, []int{3, 4}}, {true, []int{4}}} {
		opt := planFiles(t, map[string]string{"main.tf": src})
		result, err := Plan(t.Context(), opt, false, Limit{Once: c.once}, t.Output())
		var lines []int
		for _, e := range result.Edits {
			lines = append(lines, e.Range.Line)
		}
		if err != nil || !slices.Equal(lines, c.lines) {
			t.Error(c.once, result.Edits, err)
		}
	}
}

func TestPlanLeavesInputs(t *testing.T) {
	const typo = "locals { item = { name = 1 } }\noutput \"o\" { value = local.item.nmae }\n"
	opt := planFiles(t, map[string]string{"main.tf": typo})
	given := map[string][]byte{}
	opt.Files = given
	if result, err := Plan(t.Context(), opt, false, Limit{}, t.Output()); err != nil || len(result.Edits) != 1 {
		t.Fatal(result.Edits, err)
	}
	if len(given) != 0 {
		t.Error("changed the caller's files:", given)
	}
}

// A file given with --var-file is never a file to edit.
func TestPlanSkipsVarFiles(t *testing.T) {
	const typo = "locals { item = { name = 1 } }\noutput \"o\" { value = local.item.nmae }\n"
	files := map[string]string{
		"main.tf":  "module \"m\" { source = \"./m\" }\n",
		"m/a.tf":   typo,
		"other.tf": "locals { other = { name = 1 } }\noutput \"p\" { value = local.other.nmae }\n",
	}
	shadow := planFiles(t, map[string]string{"other.tf": ""}).Root
	for name, c := range map[string]struct {
		vars func(root string) []string
		want []string
	}{
		"none":     {func(string) []string { return nil }, []string{"m/a.tf", "other.tf"}},
		"relative": {func(string) []string { return []string{filepath.Join("m", "a.tf")} }, []string{"other.tf"}},
		"absolute": {func(root string) []string { return []string{filepath.Join(root, "m", "a.tf")} }, []string{"other.tf"}},
		// A file of the same name elsewhere must not pass for the configuration.
		"same name": {func(string) []string { return []string{filepath.Join(shadow, "other.tf")} }, []string{"m/a.tf"}},
	} {
		opt := planFiles(t, files)
		opt.Vars = c.vars(opt.Root)
		result, err := Plan(t.Context(), opt, false, Limit{}, io.Discard)
		var got []string
		for _, e := range result.Edits {
			got = append(got, e.File)
		}
		if err != nil || !slices.Equal(got, c.want) {
			t.Error(name, got, err)
		}
	}
}

// Without a lockfile the schema is a guess, so errors are warnings and a
// repair needs --unsafe.
func TestRepairableAssumedName(t *testing.T) {
	for _, tc := range []struct {
		code, severity string
		safe, unsafe   bool
	}{
		{"TFCK-V001", "error", true, true}, {"TFCK-V001", "warning", false, true}, {"TFCK-V001", "deferred", false, false},
		{"TFCK_EXTRA", "warning", true, true}, {"TFCK-V006", "error", false, false}, {"TFCK_TRY", "warning", false, true},
	} {
		d := analysis.Diagnostic{Code: tc.code, Severity: tc.severity}
		d.Suggestion = "name"
		if Repairable(d, false) != tc.safe || Repairable(d, true) != tc.unsafe {
			t.Errorf("%s %s", tc.code, tc.severity)
		}
		d.AmbiguousSuggestion = true
		if Repairable(d, false) || Repairable(d, true) != (tc.code == "TFCK_TRY") {
			t.Errorf("ambiguous %s %s", tc.code, tc.severity)
		}
	}
}
