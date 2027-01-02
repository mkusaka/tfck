package builtin

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zclconf/go-cty/cty"
)

// Terraform gave each of these results.
func TestFilesetPatterns(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a.txt", "sub/b.txt", "empty/"} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path+"x"), 0700); err != nil {
			t.Fatal(err)
		}
		if name != "empty/" {
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	files := func(names ...string) value {
		if len(names) == 0 {
			return cty.SetValEmpty(str)
		}
		var out []value
		for _, name := range names {
			out = append(out, cty.StringVal(name))
		}
		return cty.SetVal(out)
	}
	unsure := cty.UnknownVal(cty.Set(str)) // The result of Terraform depends on the files or is surprising.
	for _, tc := range []struct {
		dir, pattern string
		want         value // Unset for an error.
	}{
		{".", "**/", files("a.txt", "sub/b.txt")},
		{".", "./*.txt", files("a.txt")},
		{".", "sub/../*.txt", files("a.txt")},
		{".", "/", files()},
		{"a.txt", "", files(".")},
		{"a.txt", "*", files()},
		{"sub", ".", files()},
		{"absent", ".", files()},
		{".", "{a,b}.txt", files("a.txt")},
		{".", "{sub,x}/*", files("sub/b.txt")},
		{".", "[", value{}},
		{".", "[a-", value{}},
		{"empty", "[", files()},
		{".", "[ab-].txt", unsure},
		{".", "[-ab].txt", unsure},
		{".", "[!b].txt", unsure},
		{".", "[]a].txt", unsure},
		{".", "[^]b].txt", unsure},
		{".", "[^b-z].[t]xt", files("a.txt")},
		{".", "[^b].txt", files("a.txt")},
		{".", "[a-c].txt", files("a.txt")},
		{".", "**[", unsure},
		{".", "[ab].T[xt", unsure},
		{"sub", "../*.txt", unsure},
		{"sub", "..", unsure},
		{".", `su\b/*`, unsure},
		{".", "{sub/b,a}.txt", unsure},
		{".", "*{}", unsure},
		{".", "{**}", unsure},
		{".", `{\a,b}.txt`, unsure},
		{".", "{*.txt,*.tf}", files("a.txt")},
		{".", "a{,.txt}", unsure},
		{".", "{[ab],c}.txt", files("a.txt")},
	} {
		got, err := Functions(dir)["fileset"].Call([]value{cty.StringVal(tc.dir), cty.StringVal(tc.pattern)})
		if (err != nil) != (tc.want == value{}) || err == nil && !got.RawEquals(tc.want) {
			t.Errorf("fileset(%q, %q) = %#v, %v, want %#v", tc.dir, tc.pattern, got, err, tc.want)
		}
	}
}

// Terraform skips an argument that does not convert to the common type.
func TestCoalesceMixedCollections(t *testing.T) {
	f := Functions("")["coalesce"]
	set, list := cty.SetVal([]value{cty.StringVal("a")}), cty.ListVal([]value{cty.NumberIntVal(1)})
	if got, err := f.Call([]value{set, list}); err != nil || !got.RawEquals(list) {
		t.Errorf("coalesce = %#v, %v, want %#v", got, err, list)
	}
}
