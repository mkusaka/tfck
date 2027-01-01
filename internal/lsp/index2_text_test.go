package lsp

import (
	"bufio"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

func TestArgumentBoundaries(t *testing.T) {
	for _, tc := range []struct{ text, kind, path string }{
		{"resource \"thing\" \"demo\" {\n  a^\n  subnet {\n  }\n}", "resource", ""},
		{"resource \"thing\" \"demo\" {\n  a^\n}", "resource", ""},
		{"resource \"thing\" \"demo\" {\n  subnet \"label\" {\n    i^\n  }\n}", "resource", "subnet"},
		{"resource \"thing\" \"demo\" {\n  dynamic {\n    i^\n  }\n}", "resource", "dynamic"},
		{"resource \"thing\" \"demo\" {\n  dynamic \"subnet\" {\n    content {\n      inner {\n        i^\n      }\n    }\n  }\n}", "resource", "subnet.inner"},
		{"resource \"thing\" \"demo\" {\n  content {\n    i^\n  }\n}", "resource", "content"},
		{"resource \"thing\" \"demo\" {\n  dynamic \"subnet\" {\n    other {\n      i^\n    }\n  }\n}", "resource", "subnet..other"},
	} {
		pos := strings.IndexByte(tc.text, '^')
		site, ok := argumentAt(strings.Replace(tc.text, "^", "", 1), pos)
		if !ok || site.kind != tc.kind || strings.Join(site.path, ".") != tc.path {
			t.Errorf("%q: %+v, %v", tc.text, site, ok)
		}
	}
	text := "resource \"thing\" \"demo\" {\n  key =^\n  retained = 1\n}\n"
	pos := strings.IndexByte(text, '^')
	items, whole := complete(newDocument(strings.Replace(text, "^", "", 1)), pos, func(clean, kind string, labels, path []string) []Argument {
		if !strings.Contains(clean, "  retained = 1\n}") || kind != "resource" || !reflect.DeepEqual(labels, []string{"thing", "demo"}) || len(path) != 0 {
			t.Fatalf("completion overlay: %q, %q %v %v", clean, kind, labels, path)
		}
		return []Argument{{Name: "key", Type: "bool"}}
	})
	want := []object{{"label": "true", "kind": 12, "sortText": "0true"}, {"label": "false", "kind": 12, "sortText": "0false"}}
	if whole || !reflect.DeepEqual(items, want) {
		t.Fatalf("value completion: %v, %v", items, whole)
	}
	const block = "\nlocals {}"
	for _, tc := range []struct {
		pos int
		top bool
	}{{0, true}, {1, false}, {3, false}, {len(block), true}} {
		if got := topLevel(block, tc.pos); got != tc.top {
			t.Errorf("topLevel(%d) = %v", tc.pos, got)
		}
	}
}

func TestEditTextBoundaries(t *testing.T) {
	doc := newDocument("x\ny\r\nz")
	for _, text := range []string{doc.text, "\ny", ""} {
		if _, ok := newDocument(text).apply([]change{{Range: &span{position{0, -1}, position{0, 1}}, Text: "!"}}); ok {
			t.Fatal("accepted a negative column")
		}
	}
	if got := doc.pos(4); got != (position{1, 1}) {
		t.Errorf("CRLF position: %v", got)
	}
	if got, ok := doc.offset(position{0, 99}, true); got != 1 || !ok {
		t.Errorf("overlong column: %d, %v", got, ok)
	}
	for _, tc := range []struct {
		text   string
		active int
	}{{"concat([1, 2], [3", 0}, {"join(\"-\", split(\":\", x)", 1}, {"join(\"-\", [x, y]", 1}, {"join(\"-\", [x, y", 1}, {"max(1, 2, 3", 0}} {
		d := newDocument(tc.text)
		got, _ := signature(d, params{Position: d.pos(len(d.text))}).(object)
		if got["activeParameter"] != tc.active {
			t.Errorf("%q: %v", tc.text, got)
		}
	}
	for _, tc := range []struct{ source, before, tail string }{
		{`"escaped\"{`, `"escaped\"{`, "\"\n"},
		{`"hello ${local.x[0]}`, `"hello ${local.x[0]}`, "\"\n"},
		{`[1]`, `[1]`, ""},
		{`f([`, `f([`, "\n])"},
	} {
		before, tail := unfinished(tc.source)
		if before != tc.before || tail != tc.tail {
			t.Errorf("%q: %q %q, want %q %q", tc.source, before, tail, tc.before, tc.tail)
		}
	}
	text := "value = <<EOT\ninside a template\nEOT\n"
	if got := ignoreText(newDocument(text), "x.tf", 1, "TFCK_TEST"); got != "" {
		t.Errorf("comment changes a template: %q", got)
	}
	if got := ignoreText(newDocument("/*\n# inside comment\n*/\n"), "x.tf", 1, "TFCK_TEST"); got != "" {
		t.Errorf("directive inserted in block comment: %q", got)
	}
}

func FuzzEditorFormat(f *testing.F) {
	for _, s := range []string{"locals { a=1 }", "# emoji 😀\r\nlocals { n = null }\r\n", "variable {", `x = "${var.x}"`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		if len(text) > 1024 || !utf8.ValidString(text) {
			return
		}
		doc := newDocument(text)
		edits := format("x.tf", doc)
		_, ds := hclsyntax.ParseConfig([]byte(text), "x.tf", hcl.InitialPos)
		if ds.HasErrors() && len(edits) != 0 || len(format("x.tf.json", doc)) != 0 {
			t.Fatal("format changed unsupported text")
		}
		for _, e := range edits {
			r, formatted := e["range"].(span), e["newText"].(string)
			if r.Start != (position{}) || r.End != doc.pos(len(text)) {
				t.Fatal("format is not a full-buffer replacement")
			}
			applied, ok := doc.apply([]change{{Range: &r, Text: formatted}})
			if !ok || applied.text != formatted || len(format("x.tf", applied)) != 0 {
				t.Fatal("format does not round trip")
			}
			_, after := hclsyntax.ParseConfig([]byte(formatted), "x.tf", hcl.InitialPos)
			if after.HasErrors() {
				t.Fatal(after)
			}
		}
	})
}

func FuzzDocumentEdit(f *testing.F) {
	f.Add("é😀", "漢", uint16(1), uint16(2))
	f.Add("xyz", "", uint16(0), uint16(3))
	f.Fuzz(func(t *testing.T, text, insert string, a, z uint16) {
		if len(text)+len(insert) > 2048 || !utf8.ValidString(text) {
			return
		}
		text = strings.SplitN(strings.SplitN(text, "\n", 2)[0], "\r", 2)[0]
		runes := []rune(text)
		i, j := int(a)%(len(runes)+1), int(z)%(len(runes)+1)
		i, j = min(i, j), max(i, j)
		r := span{position{0, len(utf16.Encode(runes[:i]))}, position{0, len(utf16.Encode(runes[:j]))}}
		doc := newDocument(text + "\r\nnext")
		got, ok := doc.apply([]change{{Range: &r, Text: insert}})
		want := string(runes[:i]) + insert + string(runes[j:]) + "\r\nnext"
		if !ok || got.text != want || doc.text != text+"\r\nnext" {
			t.Fatalf("edit %v did not produce %q", r, want)
		}
	})
}

func FuzzEditorSyntax(f *testing.F) {
	f.Add("module \"m\" {\n  source = \"./other\"\n}", uint16(13))
	f.Add("run \"r\" {\n  variables { x = 1 }\n}", uint16(3))
	f.Add(`"${local.x[0]}`, uint16(8))
	f.Fuzz(func(t *testing.T, text string, cursor uint16) {
		if len(text) > 1024 || !utf8.ValidString(text) {
			return
		}
		pos := int(cursor) % (len(text) + 1)
		for _, name := range []string{"x.tf", "x.tf.json", "x.tftest.hcl", "x.tfvars"} {
			idx := parse(name, newDocument(text))
			for _, s := range idx.symbols {
				if s.start < 0 || s.start >= s.end || s.end > len(text) || !strings.HasSuffix(s.name, text[s.start:s.end]) {
					t.Fatalf("symbol %q has a bad source span", s.name)
				}
			}
		}
		d := newDocument(text)
		_ = signature(d, params{Position: d.pos(pos)})
		before, tail := unfinished(text)
		if strings.Count(tail, "\n") > len(text)+1 || strings.ReplaceAll(before, "\n", "") != strings.ReplaceAll(text, "\n", "") {
			t.Fatal("completion changed the typed code")
		}
		line := d.pos(pos).Line
		if got := ignoreText(d, "x.tf", line, "TFCK_FUZZ"); got != "" && strings.TrimSpace(got) != "# tfck:ignore TFCK_FUZZ" {
			t.Fatalf("invalid directive %q", got)
		}
		if q, ok := ParsePosition(text); ok {
			next, ok := ParsePosition(fmt.Sprintf("%s:%d:%d", q.File, q.Line, q.Column))
			if !ok || next.File != q.File || next.Line != q.Line || next.Column != q.Column {
				t.Fatal("position did not round trip")
			}
		}
	})
}

func FuzzProtocolCodecs(f *testing.F) {
	f.Add("é😀\r\n", "# a% b.tf", uint8(3))
	f.Add("", "a.tf", uint8(0))
	f.Fuzz(func(t *testing.T, body, component string, padding uint8) {
		if len(body)+len(component) > 2048 {
			return
		}
		head := "Content-Length: " + strconv.Itoa(len(body)) + "\r\n"
		frame := strings.Repeat("Other: field\r\n", int(padding)%30) + head + "\r\n" + body
		r := bufio.NewReader(strings.NewReader(frame + frame))
		for range 2 {
			got, err := readFrame(r)
			if err != nil || string(got) != body {
				t.Fatalf("frame round trip: %q, %v", got, err)
			}
		}
		if _, err := readFrame(bufio.NewReader(strings.NewReader(head + head + "\r\n" + body))); err == nil {
			t.Fatal("accepted ambiguous length")
		}
		if !utf8.ValidString(component) || strings.ContainsAny(component, "/\\\x00") {
			return
		}
		path := "/workspace/" + component + ".tf"
		if got := localURIPath(fileURI(path)); got != path {
			t.Fatalf("URI round trip: %q != %q", got, path)
		}
		if got := localURIPath(fileURI(path) + "?query=1"); got != "" {
			t.Fatalf("accepted URI query: %q", got)
		}
		short := shortDetail(component)
		if len([]rune(short)) > 123 || strings.ContainsAny(short, "\u2028\u2029") || strings.IndexFunc(short, unicode.IsControl) >= 0 {
			t.Fatalf("unsafe diagnostic detail: %q", short)
		}
	})
}
