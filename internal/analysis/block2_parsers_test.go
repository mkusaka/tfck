package analysis

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	hcljson "github.com/hashicorp/hcl/v2/json"
	"github.com/zclconf/go-cty/cty"
)

func block2Expr(t testing.TB, src string) hclsyntax.Expression {
	t.Helper()
	e, ds := hclsyntax.ParseExpression([]byte(src), "main.tf", hcl.InitialPos)
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	return e
}

func FuzzStateAddress(f *testing.F) {
	for _, seed := range []string{"module.app[0].data.example.item", "ephemeral.example.item[\"key\"]", "thing.item[1.5]", "resource.local.x", "module.app[each.key].thing.item[count.index]", "a.b[true]", "a.b.c", "[1, 2][each.key]", "[1, 2][count.index].attr"} {
		f.Add(seed, uint16(1))
	}
	f.Fuzz(func(t *testing.T, src string, n uint16) {
		if len(src) > 1024 {
			t.Skip()
		}
		m := &module{}
		key := cty.StringVal(src)
		scope := bindings{
			"count": cty.ObjectVal(bindings{"index": cty.NumberIntVal(int64(n))}),
			"each":  cty.ObjectVal(bindings{"key": key}),
		}
		const generated = "module.m[count.index].example.r[each.key]"
		want := fmt.Sprintf("module.m[%d].example.r[%s].", n, strconv.Quote(key.AsString()))
		j, ds := hcljson.ParseExpression([]byte(`"`+generated+`"`), "main.tf.json")
		if ds.HasErrors() {
			t.Fatal(ds)
		}
		for _, expr := range []hcl.Expression{block2Expr(t, generated), j} {
			a, bad := parseStateAddress(m.addressTraversal(expr, scope))
			if bad != nil || a.identity() != want || a.moduleOnly() {
				t.Fatalf("got %q, invalid key %v; want %q", a.identity(), bad, want)
			}
		}
		if e, ds := hclsyntax.ParseExpression([]byte(src), "main.tf", hcl.InitialPos); !ds.HasErrors() {
			a, bad := parseStateAddress(m.addressTraversal(e, scope))
			if bad != nil && a != nil {
				t.Fatalf("%q: invalid key accepted", src)
			}
			_ = a.identity()
		}
		if utf8.ValidString(src) {
			raw, _ := json.Marshal(src)
			if e, ds := hcljson.ParseExpression(raw, "main.tf.json"); !ds.HasErrors() {
				_, _ = staticTraversal(e)
				_ = providerRef(e)
				_, _ = parseStateAddress(m.addressTraversal(e, scope))
			}
		}
	})
}

func FuzzCatalogLock(f *testing.F) {
	const address = "registry.terraform.io/example/sample"
	for _, seed := range []string{"", "provider {", `provider "example/sample" { version = true }`, `provider "` + address + `" { version = "1.2.3" }`, `provider "` + address + `" { hashes = ["h1:x"] }`} {
		f.Add(seed, uint16(42))
	}
	f.Fuzz(func(t *testing.T, src string, patch uint16) {
		if len(src) > 2048 {
			t.Skip()
		}
		s := &session{Options: Options{Cache: new(SyntaxCache)}, sources: map[string][]byte{}, seen: map[string]bool{}}
		m := &module{session: s}
		version := fmt.Sprintf("1.2.%d", patch)
		lock := fmt.Sprintf("provider %q {\nversion = %q\nhashes = [\"h1:sample\"]\n}\n", address, version)
		if got := s.catalogPins([]byte("other {}\n" + lock)); len(got) != 1 || got[address] != version {
			t.Fatalf("wanted selected version %q, got %v", version, got)
		}
		if got := s.catalogPins([]byte(strings.Replace(lock, strconv.Quote(version), `""`, 1))); got != nil {
			t.Fatal("empty version did not invalidate the lock")
		}
		m.checkLockPlatforms([]byte(lock))
		if ds := s.report.Diagnostics; len(ds) != 1 || ds[0].Code != "TFCK_LOCK" || ds[0].Range.Line != 3 {
			t.Fatalf("single platform lock: %+v", ds)
		}
		s.report = Report{}
		for addr, version := range s.catalogPins([]byte(src)) {
			if addr == "" || version == "" {
				t.Fatal("accepted an empty pin")
			}
		}
		m.checkLockPlatforms([]byte(src))
		for _, d := range s.report.Diagnostics {
			if d.Code != "TFCK_LOCK" || d.Range.File != catalogLockName || d.Range.Line > strings.Count(src, "\n")+1 {
				t.Fatalf("invalid lock finding: %+v", d)
			}
		}
	})
}

func FuzzInlineIgnore(f *testing.F) {
	for _, seed := range []string{"", "tfck:ignore", "# tfck:ignore TFCK_TRY", "#\nx = \"tfck:ignore\"", "x = 1 // tfck:ignore TFCK_TRY", "/* tfck:ignore TFCK_TRY */\nx = 1", "x = <<EOF\n# tfck:ignore TFCK_TRY\nEOF"} {
		f.Add(seed, uint8(0))
	}
	f.Fuzz(func(t *testing.T, src string, form uint8) {
		if len(src) > 2048 {
			t.Skip()
		}
		const file, code = "main.tf", "TFCK_UNTYPED"
		s := &session{seen: map[string]bool{}, sources: map[string][]byte{}}
		s.readIgnores(file, []byte(src))
		last := 0
		for _, x := range s.ignores[file] {
			start, end := x.at.Start, x.at.End
			if start.Byte < last || end.Byte > len(src) || start.Line != end.Line || x.line < start.Line || !strings.Contains(src[start.Byte:end.Byte], ignoreMarker) {
				t.Fatalf("bad directive location: %+v", x)
			}
			last = end.Byte
		}
		xs := []string{"x = 1 # tfck:ignore " + code, "// tfck:ignore " + code + " reason\n\nx = 1", "x = 1 /* tfck:ignore " + code + " */", "/* tfck:ignore " + code + " */ x = 1", `x = "# tfck:ignore ` + code + `"`, "x = 1 # tfck:ignore-extra " + code}
		idx := int(form) % len(xs)
		delete(s.ignores, file)
		s.readIgnores(file, []byte(xs[idx]))
		s.sources[file] = []byte(xs[idx])
		line := strings.Count(xs[idx], "\n") + 1
		p := hcl.Pos{Line: line, Column: 1, Byte: strings.LastIndexByte(xs[idx], '\n') + 1}
		s.add(code, "warning", "untyped", hcl.Range{Filename: file, Start: p, End: p})
		s.applyIgnores()
		if got := len(s.report.Suppressed); (got == 1) != (idx < 3) {
			t.Fatalf("%q: %d suppressions", xs[idx], got)
		}
	})
}

func FuzzReportNames(f *testing.F) {
	for _, s := range []string{"", ".", "a_2-b", "_", "Z", "né", "../a/b.tf", "../.", "./a", "x[\"secret\"]", "C:a", "a\\b", "a\x7fb", "a..b"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		if !utf8.ValidString(name) {
			return // Never printed.
		}
		if len(name) > 2048 {
			t.Skip()
		}
		want := name
		if name != "" && slices.ContainsFunc(strings.Split(name, "."), func(s string) bool { return !hclsyntax.ValidIdentifier(s) }) {
			want = "<redacted>"
		}
		if got := safeAddress(name); got != want {
			t.Fatalf("address %q: got %q want %q", name, got, want)
		}
		parts := strings.Split(name, "/")
		for len(parts) > 1 && parts[0] == ".." {
			parts = parts[1:]
		}
		p := strings.Join(parts, "/")
		valid := fs.ValidPath(p) && (p != "." || name == ".")
		for _, r := range name {
			valid = valid && r != ':' && r != '\\' && !unicode.IsControl(r)
		}
		if got := safeFile(name); got != valid {
			t.Fatalf("file %q: got %t, want %t", name, got, valid)
		}
	})
}
