package docsearch

import (
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
)

func load(t *testing.T, files map[string]string, order ...string) *Index {
	t.Helper()
	fsys := fstest.MapFS{}
	for name, text := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(text)}
	}
	index, err := Load(fsys, order...)
	if err != nil {
		t.Fatal(err)
	}
	return index
}

func TestSections(t *testing.T) {
	child := "## Child!\nFirst [sentence](x.md). More.\n### Nested `item`\nBody.\n"
	index := load(t, map[string]string{
		"README.md":              "# Root\nIntroduction.\n```sh\n# not a heading\n```\n" + child + "## Child!\nAgain",
		"internal/lsp/README.md": "# Editor\n",
	}, "README.md", "internal/lsp/README.md")
	var ids []string
	for _, s := range index.Sections {
		ids = append(ids, s.ID)
	}
	if want := []string{"readme", "readme/child", "readme/nested-item", "readme/child-1", "lsp"}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("got %v, want %v", ids, want)
	}
	if s, ok := index.Lookup("readme/child"); !ok || s.Markdown != child || s.Description != "First sentence." || s.Depth != 1 {
		t.Fatalf("%+v", s)
	}
	if !strings.Contains(index.All(), "Again\n<!-- file: internal/lsp/README.md -->\n") {
		t.Fatal(index.All())
	}
}

func TestSearch(t *testing.T) {
	index := load(t, map[string]string{"a.md": "# Root\n\n## Body\nA needle, TFCK_MOVED and suppression.\n\n## Needles\nText.\n"}, "a.md")
	for query, want := range map[string]string{"needle": "a/needles", "tfck_moved": "a/body", "ignore": "a/body", "absent": ""} {
		got := ""
		if results := index.Search(query, 5); len(results) > 0 {
			got = results[0].ID
		} else if results == nil {
			t.Error("no results must encode as an empty list")
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", query, got, want)
		}
	}
	if got := index.Suggest("a/nee"); !reflect.DeepEqual(got, []string{"a/needles"}) {
		t.Fatal(got)
	}
}
