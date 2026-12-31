package lsp

import (
	"strings"
	"testing"
)

func TestArgumentAt(t *testing.T) {
	for _, tc := range []struct{ name, source, want string }{
		{"resource", "resource \"a\" \"b\" {\n  na|\n}\n", "resource a.b  na"},
		{"empty line", "resource \"a\" \"b\" {\n  x = 1\n  |\n}\n", "resource a.b  "},
		{"nested", "resource \"a\" \"b\" {\n  rule {\n    p|\n  }\n}\n", "resource a.b rule p"},
		{"dynamic content", "resource \"a\" \"b\" {\n  dynamic \"rule\" {\n    for_each = []\n    content {\n      p|\n    }\n  }\n}\n", "resource a.b rule p"},
		{"module", "module \"m\" {\n  source = \"./m\"\n  |\n}\n", "module m  "},
		{"middle of a name", "module \"m\" {\n  so|urce\n}\n", "module m  so"},
		{"value", "module \"m\" {\n  source = lo|\n}\n", ""},
		{"existing argument", "module \"m\" {\n  so|urce = 1\n}\n", ""},
		{"object key", "module \"m\" {\n  tags = {\n    na|\n  }\n}\n", ""},
		{"heredoc", "module \"m\" {\n  text = <<EOT\n  na|\nEOT\n}\n", ""},
		{"top level", "reso|\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, after, _ := strings.Cut(tc.source, "|")
			site, ok := argumentAt(before+after, len(before))
			got := ""
			if ok {
				got = site.kind + " " + strings.Join(site.labels, ".") + " " + strings.Join(site.path, ".") + " " + site.partial
			}
			if got != tc.want || ok && len(site.text) != len(before+after) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
