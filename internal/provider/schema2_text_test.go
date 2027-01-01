package provider

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/agext/levenshtein"
	"github.com/zclconf/go-cty/cty"
)

func TestGenerateCatalogRejectsConflictingManifests(t *testing.T) {
	root := t.TempDir()
	file := func(name, input string) string {
		t.Helper()
		p := filepath.Join(root, name+".json")
		if err := os.WriteFile(p, []byte(input), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	const first = `{"provider":"registry.terraform.io/example/sample","version":"1.0.0","resources":{"sample_first":{"name":[{"kind":"enum","values":["ok"]}]}}}`
	const second = `{"provider":"registry.terraform.io/example/sample","version":"1.0.0","resources":{"sample_second":{"name":[{"kind":"integer_range","min":0,"max":10}]}}}`
	one, two := file("first", first), file("second", second)
	var a, b bytes.Buffer
	if err := GenerateCatalog(&a, one, two); err != nil {
		t.Fatal(err)
	}
	if err := GenerateCatalog(&b, two, one); err != nil || !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Fatalf("catalog depends on input order: %v, %s and %s", err, &a, &b)
	}
	for name, invalid := range map[string]string{
		"mixed versions":    strings.Replace(second, "1.0.0", "2.0.0", 1),
		"invalid address":   strings.Replace(second, schema2Address, "bad address", 1),
		"empty resources":   `{"provider":"` + schema2Address + `","version":"1.0.0","resources":{}}`,
		"empty group":       `{"provider":"` + schema2Address + `","version":"1.0.0","resources":{"sample_empty":{}}}`,
		"duplicate group":   first,
		"trailing document": second + ` {}`,
	} {
		var out bytes.Buffer
		if err := GenerateCatalog(&out, one, file(name, invalid)); err != invalidCatalog || out.Len() != 0 {
			t.Errorf("%s: got %s, %v", name, &out, err)
		}
	}
}

func TestProviderAddressesAndSuggestions(t *testing.T) {
	for raw, want := range map[string]string{
		"example/sample": schema2Address, schema2Address: schema2Address,
		"EXAMPLE/SAMPLE": schema2Address, "sample": "", "bad host/example/sample": "", "registry.terraform.io/example/sample/extra": "",
	} {
		if got := SourceAddress(raw); got != want {
			t.Errorf("SourceAddress(%q) = %q, want %q", raw, got, want)
		}
	}
	for _, tc := range []struct{ input, first, second, want string }{
		{"amy", "any", "air", "any"}, {"x", "by", "ax", "ax"}, {"cat", "cut", "cap", "cap"}, {"åx", "ax", "åy", "ax"},
	} {
		wantTie := levenshtein.Distance(tc.input, tc.first, nil) == levenshtein.Distance(tc.input, tc.second, nil)
		for _, candidates := range [][]string{{tc.first, tc.second}, {tc.second, tc.first}} {
			got, tie := ClosestMatch(tc.input, candidates)
			if got != tc.want || tie != wantTie {
				t.Errorf("closest %q in %v: got %q, %t; want %q, %t", tc.input, candidates, got, tie, tc.want, wantTie)
			}
		}
	}
}

func FuzzProviderText(f *testing.F) {
	for _, s := range []string{"example/sample", "bad host/example/sample", "node at '/work/private/file' was absent", "unicode\u202fand\u200bcontrols\x00", strings.Repeat("界", 1030), "cats", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 4096 {
			return
		}
		ascii := strings.IndexFunc(s, func(r rune) bool { return r > unicode.MaxASCII }) < 0 // The library normalizes some other names only the first time.
		if address := SourceAddress(s); ascii && address != "" && SourceAddress(address) != address {
			t.Fatalf("address is not canonical: %q", address)
		}
		out := boundedProviderText(cleanProviderText(s))
		if !utf8.ValidString(out) || utf8.RuneCountInString(out) > 1024 || strings.ContainsFunc(out, func(r rune) bool {
			return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r != ' ' && unicode.IsSpace(r)
		}) {
			t.Fatalf("unsafe text: %q", out)
		}
		v := cty.StringVal(s)
		if got := Display(v.Mark("sensitive")); got != "" {
			t.Fatalf("rendered marked input: %q", got)
		}
		if got := TypeName(cty.Object(map[string]cty.Type{s: cty.String})); strings.ContainsRune(got, '\x00') {
			t.Fatalf("unprintable type: %q", got)
		}
		if utf8.ValidString(s) && len(s) > 0 && len(s) <= 80 {
			candidates := []string{"cats", "dogs", "name", "sample", s[:len(s)/2], s[len(s)/2:]}
			best, want, amb := 3, "", false
			for _, c := range candidates {
				n := levenshtein.Distance(s, c, nil)
				if n < best {
					best, want, amb = n, c, false
				} else if n == best && want != "" && c != want {
					want, amb = min(want, c), true
				}
			}
			if got, tie := ClosestMatch(s, candidates); got != want || tie != amb {
				t.Fatalf("closest match: got %q, %t; want %q, %t", got, tie, want, amb)
			}
		}
	})
}

func FuzzCatalogDecoder(f *testing.F) {
	for _, s := range []string{
		`{"version":1,"resources":{"sample_item":{"name":[{"kind":"regex","pattern":"^ok$"}],"count":[{"kind":"integer_range","min":0,"max":10}]}}}`,
		`{"version":1,"resources":{"sample_item":{"name":[{"kind":"enum","values":["a","b"],"ignore_case":true}]}}}`,
		`{"version":1,"resources":{"sample_item":{"name":[{"kind":"required_with","fields":["count"]}]}}}`,
		`{"version":1,"resources":{}} {}`, `null`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > 4096 {
			return
		}
		var doc, roundtrip catalog
		if decodeStrict([]byte(input), &doc) != nil || doc.Version != 1 || doc.validate() != nil {
			return
		}
		data, err := json.Marshal(doc)
		if err != nil || decodeStrict(data, &roundtrip) != nil || roundtrip.validate() != nil {
			t.Fatalf("catalog could not be reloaded: %s", data)
		}
		for name, group := range doc.Resources {
			for field, limits := range group {
				other := roundtrip.Resources[name][field]
				if len(limits) != len(other) {
					t.Fatal("changed constraint count")
				}
				for i, c := range limits {
					d := other[i]
					c.pattern, d.pattern = nil, nil
					if c.Kind == "integer_range" {
						if c.Kind != d.Kind || c.Min != d.Min || c.Max != d.Max {
							t.Fatalf("changed endpoints: %+v -> %+v", c, d)
						}
					} else if !reflect.DeepEqual(c, d) {
						// JSON omits empty slices, which carry no constraint.
						if len(c.Fields) == 0 {
							c.Fields = nil
						}
						if len(c.Values) == 0 {
							c.Values = nil
						}
						if !reflect.DeepEqual(c, d) {
							t.Fatalf("changed constraint: %+v -> %+v", c, d)
						}
					}
				}
			}
		}
	})
}

func FuzzProviderLockfile(f *testing.F) {
	root := f.TempDir()
	path := filepath.Join(root, ".terraform.lock.hcl")
	f.Add("")
	f.Add("provider \"" + schema2Address + "\" {\nversion = \"1.2.3\"\nhashes = [\"" + cacheTestHash + "\"]\n}\n")
	f.Add("provider \"" + schema2Address + "\" {\nversion = other.version\n}\n")
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 4096 {
			return
		}
		if err := os.WriteFile(path, []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
		providers, _, err := readLockedProviders(t.Context(), root)
		if err != nil && (len(providers) != 0 || err != invalidLock) {
			t.Fatalf("inconsistent lockfile error: %v", err)
		}
		seen := map[string]bool{}
		for _, p := range providers {
			if p.address == "" || seen[p.address] || SourceAddress(p.address) != p.address || p.version == "" {
				t.Fatalf("invalid provider selection: %+v", p)
			}
			seen[p.address] = true
		}
	})
}
