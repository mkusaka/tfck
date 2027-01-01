package lsp

import (
	"strings"
	"testing"
)

// The selected code stands between < and >.
func TestRemovalTakesOwnLines(t *testing.T) {
	for _, tc := range []struct{ name, source, want string }{
		{"whole line", "a = 1\n<b = 2>\nc = 3\n", "a = 1\nc = 3\n"},
		{"indentation", "x {\n \t<b = 2> \t\r\n  c = 3\n}\n", "x {\n  c = 3\n}\n"},
		{"end of file", "a = 1\n<b = 2>", "a = 1\n"},
		{"everything", "<b = 2>", ""},
		{"trailing comment", "<b = 2> # note\nc = 3\n", "c = 3\n"},
		{"trailing slashes", "<b = 2> // note\nc = 3\n", "c = 3\n"},
		{"slash alone", "x = [<1> / 2]\n", "x = [ / 2]\n"},
		{"division", "<1> / 2\n", " / 2\n"},
		{"slash in second place", "<1>x/\n", "x/\n"},
		{"slash at the end", "<1>/", "/"},
		{"hash at the end", "a = 1\n<b = 2>#", "a = 1\n"},
		{"slashes at the end", "a = 1\n<b = 2>//", "a = 1\n"},
		{"code before", "x { <b = 2>\n}\n", "x { \n}\n"},
		{"code after", "<b = 2>, c\nd\n", ", c\nd\n"},
		{"comment above", "a = 1\n  # about b\n  // more\n<b = 2>\nc = 3\n", "a = 1\nc = 3\n"},
		{"comment at the top", "# license\n<b = 2>\nc = 3\n", "# license\nc = 3\n"},
		{"two blank lines meet", "a = 1\n\n<b = 2>\n \nc = 3\n", "a = 1\n\nc = 3\n"},
		{"blank lines after an opening brace", "x {\n<b = 2>\n\nc = 3\n}\n", "x {\nc = 3\n}\n"},
		{"blank line stays", "a = 1\n<b = 2>\n\nc = 3\n", "a = 1\n\nc = 3\n"},
		{"several lines", "a = 1\n<b {\n  c = 1\n}>\nd = 3\n", "a = 1\nd = 3\n"},
	} {
		start := strings.Index(tc.source, "<")
		end := strings.Index(tc.source, ">") - 1
		text := strings.NewReplacer("<", "", ">", "").Replace(tc.source)
		from, to := removal(text, start, end)
		if got := text[:from] + text[to:]; got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
