package fix

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/analysis"
)

func FuzzFixPositions(f *testing.F) {
	f.Add("a\r\n😀e\u0301\n", uint16(1), uint16(2), uint16(4), uint16(1))
	f.Add("\xff\n", uint16(1), uint16(1), uint16(1), uint16(2))
	f.Add("", uint16(0), uint16(0), uint16(0), uint16(1))
	f.Fuzz(func(t *testing.T, src string, l, c, el, ec uint16) {
		if len(src) > 2048 {
			return
		}
		lines := strings.Split(src, "\n")
		offset := func(line, col uint16) (int, bool) {
			if line == 0 || int(line) > len(lines) || col == 0 {
				return 0, false
			}
			i := 0
			for at := range lines[line-1] {
				if i == int(col)-1 {
					return at + len(src) - len(strings.Join(lines[line-1:], "\n")), true
				}
				i++
			}
			return len(src) - len(strings.Join(lines[line-1:], "\n")) + len(lines[line-1]), i == int(col)-1
		}
		a, okA := offset(l, c)
		b, okB := offset(el, ec)
		loc := analysis.Location{Line: int(l), Column: int(c), EndLine: int(el), EndColumn: int(ec)}
		p := positions([]byte(src))
		got, ok := p.span(loc)
		if wantOK := okA && okB && a <= b; ok != wantOK || ok && got != (Span{a, b}) {
			t.Fatalf("span of %q at %+v: %v, %v; want %d:%d, %v", src, loc, got, ok, a, b, wantOK)
		}
		if ok {
			gl, gc := p.position(got.Start)
			gel, gec := p.position(got.End)
			if gl != loc.Line || gc != loc.Column || gel != loc.EndLine || gec != loc.EndColumn {
				t.Fatal("source span did not round-trip", loc, got)
			}
		}
	})
}

func FuzzFixConfigPath(f *testing.F) {
	for _, name := range []string{"a b/main.tf", "../b.tf.json", "../../a/../b.tf", "a/.terraform/modules/main.tf", "a\\b.tf", "a\x00b.tf", "a//b.tf", "a:"} {
		f.Add(name)
	}
	f.Fuzz(func(t *testing.T, name string) {
		if len(name) > 1024 {
			return
		}
		parts := strings.Split(name, "/")
		first := 0
		for first+1 < len(parts) && parts[first] == ".." {
			first++
		}
		if got, want := configTail(name), strings.Join(parts[first:], "/"); got != want {
			t.Fatalf("configTail(%q) = %q, want %q", name, got, want)
		}
		local := fs.ValidPath(name) && (strings.HasSuffix(name, ".tf") || strings.HasSuffix(name, ".tf.json"))
		for _, p := range parts {
			local = local && p != ".terraform"
			for _, r := range p {
				local = local && !unicode.IsControl(r) && r != ':' && r != '\\'
			}
		}
		if got := configPath(name); got != local {
			t.Fatalf("configPath(%q) = %v, want %v", name, got, local)
		}
	})
}

func FuzzFixQuotedToken(f *testing.F) {
	f.Add("\"é\"", "", false)
	f.Add("[\n \"old\"\t]", "old", true)
	f.Add("(\"old\"]", "old", true)
	f.Add("", "", true)
	plain := regexp.MustCompile(`^"([^"]+)"$`)
	indexed := regexp.MustCompile(`^\[[ \t\r\n]*"([^"]+)"[ \t\r\n]*\]$`)
	f.Fuzz(func(t *testing.T, raw, key string, bracket bool) {
		if len(raw)+len(key) > 1024 || !utf8.ValidString(raw) {
			return // Files with other encodings are rejected as a whole.
		}
		re := plain
		if bracket {
			re = indexed
		}
		m := re.FindStringSubmatchIndex(raw)
		wantOK := m != nil && hclsyntax.ValidIdentifier(raw[m[2]:m[3]]) && (!bracket || raw[m[2]:m[3]] == key)
		const prefix = "x = "
		out, ok := (syntax{text: prefix + raw}).quoted(Span{len(prefix), len(prefix) + len(raw)}, bracket, key)
		if ok != wantOK || ok && out != (Span{len(prefix) + m[2], len(prefix) + m[3]}) {
			t.Fatalf("quoted(%q, %q, %v) = %v, %v; want match %v", raw, key, bracket, out, ok, m)
		}
	})
}

func FuzzFixRebase(f *testing.F) {
	f.Add("abc", "1", "", "2", "replacement", uint16(0), uint16(0))
	f.Add("", "abc", "XYZ", "d", "", uint16(0), uint16(1))
	f.Add("p", "a", "longer", "abcdef", "!", uint16(1), uint16(4))
	f.Fuzz(func(t *testing.T, prefix, removed, inserted, suffix, replacement string, a, b uint16) {
		if len(prefix)+len(removed)+len(inserted)+len(suffix)+len(replacement) > 2048 || removed == "" && inserted == "" {
			return
		}
		src := prefix + removed + suffix
		first := change{Span{len(prefix), len(prefix) + len(removed)}, inserted}
		newText := prefix + inserted + suffix
		start, end := int(a)%(len(newText)+1), int(b)%(len(newText)+1)
		start, end = min(start, end), max(start, end)
		next := change{Span{start, end}, replacement}
		before := start < len(prefix) && end <= len(prefix)
		after := start > len(prefix) && start >= len(prefix)+len(inserted)
		got, ok := rebaseChanges([]change{next}, []change{first})
		if ok != (before || after) {
			t.Fatalf("edit %v on %q: got %v, %v", next, newText, got, ok)
		}
		if ok {
			both := []change{first, got[0]}
			if before {
				both[0], both[1] = both[1], both[0]
			}
			if out, want := string(apply([]byte(src), both)), newText[:start]+replacement+newText[end:]; out != want {
				t.Fatalf("applying rebased edits = %q, want %q", out, want)
			}
		}
	})
}
