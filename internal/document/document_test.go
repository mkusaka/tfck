package document

import (
	"strings"
	"testing"
)

func TestFirstReference(t *testing.T) {
	page := []byte("```hcl\nresource \"a_b\" \"c\" {\n" +
		"  p = a_x.y[\"k\"].id\n  q = a_x.y[0].id\n  r = a_x.y.id\n  s = var.z\n  t = var.z\n}\n```\n")
	want := ""
	for range 50 { // The parser keeps arguments in a map.
		examples, _ := Examples("x.md", page, func(string) string { return "" })
		if len(examples) != 1 {
			t.Fatal(examples)
		}
		e := examples[0]
		if e.Addresses["a_x.y"].Start.Line != 3 || e.Addresses["var.z"].Start.Line != 6 {
			t.Fatal(e.Addresses)
		}
		if want == "" {
			want = string(e.Assumed)
		}
		if string(e.Assumed) != want || !strings.Contains(want, "count = var.tfck-assumed") {
			t.Fatalf("%s\n%s", e.Assumed, want)
		}
	}
}
