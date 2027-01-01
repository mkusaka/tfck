package analysis

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// Where a tfck:ignore comment applies: its own line, or the next line of code
// when it stands alone. {E} is an expression with one TFCK_REFERENCE error.
func TestIgnoreCommentPlacement(t *testing.T) {
	const bad, unused = "TFCK_REFERENCE", "TFCK_IGNORE"
	for _, tc := range []struct{ name, source, want string }{
		{"trailing hash", "a = {E} # tfck:ignore TFCK_REFERENCE", ""},
		{"trailing slashes", "a = {E} //tfck:ignore TFCK_REFERENCE why", ""},
		{"trailing block", "a = {E} /* tfck:ignore TFCK_REFERENCE */", ""},
		{"above", "# tfck:ignore TFCK_REFERENCE\n\n// other\na = {E}", ""},
		{"block above", "/*tfck:ignore TFCK_REFERENCE*/\na = {E}", ""},
		{"several codes", "# tfck:ignore TFCK_TRY,TFCK_REFERENCE\na = {E}", ""},
		{"only the next line", "# tfck:ignore TFCK_REFERENCE\nb = 1\na = {E}", unused + " 2, " + bad + " 4"},
		{"a trailing comment is not above", "b = 1 # tfck:ignore TFCK_REFERENCE\na = {E}", unused + " 2, " + bad + " 3"},
		{"multi-line block comment", "/* tfck:ignore TFCK_REFERENCE\n*/\na = {E}", bad + " 4"},
		{"before code on its line", "/* tfck:ignore TFCK_REFERENCE */ a = {E}", bad + " 2"},
		{"longer word", "a = {E} # tfck:ignored TFCK_REFERENCE", bad + " 2"},
		{"no codes", "a = {E} # tfck:ignore", unused + " 2, " + bad + " 2"},
		{"empty code", "a = {E} # tfck:ignore TFCK_REFERENCE,", unused + " 2, " + bad + " 2"},
		{"unknown code", "b = 1 # tfck:ignore NOPE", unused + " 2"},
		{"unused", "b = 1 # tfck:ignore TFCK_REFERENCE", unused + " 2"},
		{"last line", "b = 1\n}\n# tfck:ignore TFCK_REFERENCE\nlocals {", unused + " 4"},
		{"after a heredoc", "b = <<-EOT\n    x\n  EOT\n# tfck:ignore TFCK_REFERENCE\na = {E}", ""},
		{"end of a multi-line template", "b = <<-EOT\n    x\n  EOT\n  c = 1 # tfck:ignore TFCK_REFERENCE\na = {E}", unused + " 5, " + bad + " 6"},
	} {
		src := "locals {\n" + strings.ReplaceAll(tc.source, "{E}", "var.nope") + "\n}"
		if got := found(t, snapshot(t, src)); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// An unused comment is reported only if the named check could have run.
func TestUnusedIgnoreNeedsTheCheck(t *testing.T) {
	for _, tc := range []struct {
		code             string
		strict, concrete bool
		want             bool
	}{
		{"TFCK_NULL_META", true, false, true},
		{"TFCK_NULL_META", false, false, false},
		{"TFCK_NULL_META", true, true, false},
		{"TFCK_NULL_USE", false, false, true},
		{"TFCK_NULL_USE", false, true, false},
		{"TFCK_COMPARE", false, false, true},
		{"TFCK_COMPARE", false, true, false},
		{"TFCK_COERCE", true, false, true},
		{"TFCK_COERCE", false, false, false},
		{"TFCK_REQUIRED", false, true, true},
		{"TFCK_REQUIRED", false, false, false},
		{"TFCK_INPUT_UNAVAILABLE", false, true, false},
		{"TFCK_UNUSED", false, false, false},
		// No provider means no schema, catalog or plugin.
		{"TFCK_LIFECYCLE_PATH", false, false, false},
		{"TFCK_RANGE", false, false, false},
		{"TFCK-V001", false, false, false},
		{"TFCK-V005", false, false, false},
		{"TFCK-V007", false, false, false},
		{"TFCK-V008", false, false, false},
		{"TFCK-V010", false, false, false},
		{"TFCK-V011", false, false, false},
		{"TFCK_REFERENCE", false, false, true},
	} {
		opt := snapshot(t, "locals {} # tfck:ignore "+tc.code)
		opt.Strict, opt.Concrete = tc.strict, tc.concrete
		want := ""
		if tc.want {
			want = "TFCK_IGNORE 1"
		}
		if got := found(t, opt, "TFCK_IGNORE"); got != want {
			t.Errorf("%+v: got %q", tc, got)
		}
	}
	// A file that was not analyzed completely can hide the finding.
	for _, src := range []string{
		"# tfck:ignore TFCK_REFERENCE\nresource \"terraform_data\" \"a\" { count = \"x\" }",
		"module \"m\" { source = \"example/remote/aws\" } # tfck:ignore TFCK_REFERENCE\nlocals {} # tfck:ignore TFCK_REFERENCE",
		"locals {} # tfck:ignore TFCK_REFERENCE\nlocals {",
	} {
		if got := found(t, snapshot(t, src), "TFCK_IGNORE"); got != "" {
			t.Errorf("%s: %s", src, got)
		}
	}
}

// Suppressing keeps the counts right and leaves other files alone.
func TestIgnoreAccounting(t *testing.T) {
	opt := snapshot(t, "locals { a = var.x } # tfck:ignore TFCK_REFERENCE\nlocals { b = var.y }")
	opt.Files["other.tf"] = []byte("\nlocals { c = var.z }")
	r := check(t, opt)
	if r.Errors != 2 || len(r.Diagnostics) != 2 || len(r.Suppressed) != 1 || len(r.InSource) != 1 || r.Suppressed[0] != r.InSource[0].ID || r.InSource[0].Range.Line != 1 {
		t.Fatalf("%+v", r)
	}
}

// The editor buffer wins over the file, a closed buffer is a missing file,
// and one view of the disk does not change under an analysis.
func TestSourceViews(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.tf")
	m := &module{session: &session{rootDir: dir, Options: Options{Disk: new(Disk), Files: map[string][]byte{"open.tf": []byte("o"), "gone.tf": nil}}}}
	read := func(name string) string {
		b, err := m.source(name)
		if errors.Is(err, fs.ErrNotExist) {
			return "-"
		}
		return string(b)
	}
	if got := read("later.tf") + read("open.tf") + read("gone.tf"); got != "-o-" {
		t.Fatal(got)
	}
	if err := os.WriteFile(path, []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := read("a.tf"); got != "1" {
		t.Fatal(got)
	}
	entries, err := m.Disk.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatal(entries, err)
	}
	if err := os.WriteFile(path, []byte("2"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "later.tf"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	again, err := m.Disk.ReadDir(dir)
	if err != nil || len(again) != 1 || read("a.tf") != "1" || read("later.tf") != "-" {
		t.Fatal("the view changed", again, err)
	}
}

// The shared syntax cache returns the parse of the given text, stays within
// its limits and counts what it holds.
func TestSyntaxCacheLimits(t *testing.T) {
	c := new(SyntaxCache)
	parse := func(name, src string) {
		t.Helper()
		calls := 0
		for range 2 {
			p := c.parse(name, []byte(src), func() (*hcl.File, hcl.Diagnostics) {
				calls++
				// The cache does not look into the tree, so none is built.
				return &hcl.File{Body: &hclsyntax.Body{}, Bytes: []byte(src)}, nil
			})
			if p.file == nil || string(p.file.Bytes) != src {
				t.Fatalf("stale parse of %s", name)
			}
		}
		total := 0
		for _, e := range c.entries {
			total += e.size
		}
		if total != c.bytes || total > 8<<20 || len(c.entries) > 512 {
			t.Fatalf("%d entries, %d bytes, counted %d", len(c.entries), total, c.bytes)
		}
		if len(src) <= 8<<20 && calls != 1 {
			t.Fatalf("%s parsed %d times", name, calls)
		}
	}
	parse("a.tf", "a = 1")
	parse("a.tf", "a = 22")
	parse("a.tf", "a = 3")
	for i := range 515 {
		parse(fmt.Sprintf("%d.tf", i), "a = 1")
	}
	large := "#" + strings.Repeat("x", 3<<20)
	for i := range 3 {
		parse(fmt.Sprintf("large%d.tf", i), large)
	}
	parse("huge.tf", "#"+strings.Repeat("x", 8<<20))
	if c.entries["huge.tf"].file != nil {
		t.Fatal("a file over the limit was kept")
	}
	var none *SyntaxCache
	if p := none.parse("a.tf", nil, func() (*hcl.File, hcl.Diagnostics) { return &hcl.File{}, nil }); p.file == nil {
		t.Fatal("no cache")
	}
}
