package fix

import (
	"bytes"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/analysis"
)

func TestConflictingSplices(t *testing.T) {
	one := func(s Span, text string) *repair {
		return &repair{file: "main.tf", changes: []change{{s, text}}, findings: []finding{{diagnostic: analysis.Diagnostic{Code: "TFCK_EXTRA"}}}}
	}
	a, b, c := one(Span{0, 7}, "name"), one(Span{4, 8}, "tags"), one(Span{8, 10}, "key")
	var stderr strings.Builder
	kept := withoutConflicts([]*repair{a, b, c}, &skipNotes{stderr: &stderr})
	if len(kept) != 1 || kept[0] != c || strings.Count(stderr.String(), "overlapping edits") != 2 {
		t.Fatal(kept, stderr.String())
	}
}

func TestApplySplices(t *testing.T) {
	src := []byte("a\x00\r\n😃tail")
	edits := []change{{Span{0, 0}, "!"}, {Span{1, 2}, ""}, {Span{2, 4}, "\n"}, {Span{8, 10}, "β"}, {Span{12, 12}, "]"}}
	if got := apply(src, edits); string(got) != "!a\n😃βil]" || string(src) != "a\x00\r\n😃tail" {
		t.Fatalf("wrong patch: %q (original %q)", got, src)
	}
	if got := apply(src, nil); !bytes.Equal(got, src) {
		t.Fatal("empty patch changed the source")
	}

	const seed = 2357
	rng := rand.New(rand.NewPCG(seed, 0))
	for i := range 256 {
		src := make([]byte, rng.IntN(80))
		for j := range src {
			src[j] = byte(rng.Uint32())
		}
		var edits []change
		for start := rng.IntN(len(src) + 1); start <= len(src); {
			end := start + rng.IntN(len(src)-start+1)
			edits = append(edits, change{Span{start, end}, string(rune('a' + rng.IntN(26)))})
			start = max(start+1, end) + rng.IntN(3)
		}
		want := string(src)
		for _, e := range slices.Backward(edits) {
			want = want[:e.Start] + e.text + want[e.End:]
		}
		if got := apply(src, edits); string(got) != want {
			t.Fatalf("seed %d case %d: got %q, want %q", seed, i, got, want)
		}
	}
}

func TestVerificationRejectsRemainingWarning(t *testing.T) {
	const source = `variable "item" { type = object({ name = string }) }
locals { result = lookup(var.item, "nmae", "unused") }
`
	opt := analysis.Options{Root: t.TempDir(), Files: map[string][]byte{"main.tf": []byte(source)}, FixSources: true}
	before, err := analysis.Analyze(t.Context(), opt)
	if err != nil || len(before.Diagnostics) != 1 || before.Diagnostics[0].Code != "TFCK_HIDDEN_ATTRIBUTE" {
		t.Fatal(before.Diagnostics, err)
	}
	d := before.Diagnostics[0]
	at := strings.Index(source, "nmae")
	wrong := &repair{file: "main.tf", safety: "safe", changes: []change{{Span{at, at + len("nmae")}, "wrong"}}, findings: []finding{{diagnostic: d}}}
	trial, err := verifyBatch(t.Context(), opt, before, []*repair{wrong})
	if err != nil || len(trial.newErrors) != 0 || trial.remaining != 1 {
		t.Fatalf("expected the warning to remain without adding an error: %+v, %v", trial, err)
	}
	var stderr strings.Builder
	kept, _, overlays, err := verify(t.Context(), opt, before, []*repair{wrong}, &skipNotes{stderr: &stderr}, nil)
	if err != nil || len(kept) != 0 || string(overlays["main.tf"]) != source || !strings.Contains(stderr.String(), "verification still found the diagnostic") {
		t.Fatal(kept, err, stderr.String())
	}
}

func TestWritePreservesModeAndRejectsChangedFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	root := t.TempDir()
	name := filepath.Join(root, "main.tf")
	const text = `output "result" { value = ({ name = 1 }).nmae }`
	if err := os.WriteFile(name, []byte(text), 0640); err != nil {
		t.Fatal(err)
	}
	result, err := Plan(t.Context(), analysis.Options{Root: root}, false, Limit{}, t.Output())
	if err != nil || len(result.Edits) != 1 {
		t.Fatal(result.Edits, err)
	}
	later := []byte(text + "\n# Concurrent edit\n")
	if err := os.WriteFile(name, later, 0640); err != nil {
		t.Fatal(err)
	}
	if err := result.Write(t.Context(), root); err == nil || !strings.Contains(err.Error(), "source changed") {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(name); err != nil || !bytes.Equal(got, later) {
		t.Fatal("the concurrent edit was not preserved", err)
	}
	if err := os.WriteFile(name, []byte(text), 0640); err != nil {
		t.Fatal(err)
	}
	if err := result.Write(t.Context(), root); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(name)
	if err != nil || st.Mode().Perm() != 0640 {
		t.Fatal(st, err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 1 {
		t.Fatal("temporary file left behind", err)
	}
}

func TestPlanSkipsLinkedFiles(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	const text = `output "result" { value = ({ name = 1 }).nmae }`
	if err := os.WriteFile(filepath.Join(other, "main.tf"), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, "main.tf"), filepath.Join(root, "main.tf")); err != nil {
		t.Skip("symlinks unavailable")
	}
	result, err := Plan(t.Context(), analysis.Options{Root: root}, false, Limit{}, t.Output())
	if err != nil || len(result.Edits) != 0 {
		t.Fatal(result.Edits, err)
	}
}

func TestWriteRejectsNewSymlink(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "main.tf")
	const text = `output "result" { value = ({ name = 1 }).nmae }`
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := Plan(t.Context(), analysis.Options{Root: root}, false, Limit{}, t.Output())
	if err != nil || len(result.Edits) != 1 {
		t.Fatal(result.Edits, err)
	}
	outside := filepath.Join(t.TempDir(), "main.tf")
	if err := os.Rename(path, outside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Skip("symlinks unavailable")
	}
	if err := result.Write(t.Context(), root); err == nil {
		t.Fatal("wrote through a newly substituted symlink")
	}
	if b, err := os.ReadFile(outside); err != nil || string(b) != text {
		t.Fatal("modified source outside the root", err)
	}
}
