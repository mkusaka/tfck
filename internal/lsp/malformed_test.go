package lsp

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/selector"
)

func TestMoveWithoutReferences(t *testing.T) {
	root, _ := workspaceFixture(t, map[string]string{"app/main.tf": "locals {}\n"})
	w := OpenWorkspace(t.Context(), root, []string{root}, []string{root}, func(string) bool { return true })
	got, err := w.Move(filepath.Join(root, "app"), filepath.Join(root, "other"))
	if err != nil || len(got.Edits) != 0 || got.From == "" || got.To == "" {
		t.Errorf("got %+v, %v, want a move without edits", got, err)
	}
}

func TestSymbolsSkipBlocksWithoutLabels(t *testing.T) {
	root, p := workspaceFixture(t, map[string]string{"main.tf": "variable {}\noutput {}\nprovider {}\nresource \"a_b\" {}\nmodule {}\nvariable \"kept\" {}\n"})
	nodes := p.nodes(root, root)
	if len(nodes) != 1 || nodes[0].key != "var.kept" {
		t.Errorf("got %d nodes, want only the variable with a name", len(nodes))
	}
}

// A renamed resource needs a moved block, which cannot be added to JSON.
func TestRenameInJSON(t *testing.T) {
	root, p := workspaceFixture(t, map[string]string{"main.tf.json": `{"resource":{"terraform_data":{"sample":{}}},"variable":{"size":{}}}`})
	for name, want := range map[string]int{"sample": -32803, "size": 0} {
		q := at(t, p, root, "main.tf.json", name)
		q.NewName = "next"
		if got, code := p.navigate("textDocument/rename", root, "main.tf.json", q); code != want || (got == nil) != (want != 0) {
			t.Errorf("renaming %s gives %v with code %d, want %d", name, got, code, want)
		}
	}
}

func TestRenameFindsEveryFormInJSON(t *testing.T) {
	files := map[string]string{
		"main.tf": "variable \"v\" {}\nprovider \"ex\" {\n  alias = \"east\"\n}\ndata \"ex_db\" \"d\" {}\n",
		"uses.tf.json": `{"output": {"o": {"value": "${join(\", \u00e9\ud83d\ude00\", [var.v])}", "depends_on": ["data.ex_db.d"]}},
			"resource": {"ex_a": {"b": {"provider": "ex.east", "lifecycle": {"replace_triggered_by": ["data.ex_db.d.id"]}}}},
			"module": {"m": {"source": "./m", "providers": {"ex": "ex.east"}}}}`,
	}
	for name, want := range map[string][]string{"variable \"v": {"[var.next]"}, "east": {`"provider": "ex.next"`, `{"ex": "ex.next"}`}, "\"ex_db\" \"d": {`["data.ex_db.next"]`, `["data.ex_db.next.id"]`}} {
		root, p := workspaceFixture(t, files)
		q := at(t, p, root, "main.tf", name)
		q.NewName = "next"
		got, code := p.navigate("textDocument/rename", root, "main.tf", q)
		if code != 0 {
			t.Fatal(name, code)
		}
		text := changed(t, root, files, got)["uses.tf.json"]
		for _, part := range want {
			if !strings.Contains(text, part) {
				t.Errorf("renaming %s: %q is missing in\n%s", name, part, text)
			}
		}
	}
}

func TestValueOfNegativeZero(t *testing.T) {
	root, _ := workspaceFixture(t, map[string]string{"main.tf": "output \"o\" {\n  value = -(0)\n}\n"})
	w := OpenWorkspace(t.Context(), root, []string{root}, []string{root}, func(string) bool { return true })
	got, err := w.Select(Query{All: true}, true)
	if err != nil || len(got.Hits) != 1 || got.Hits[0].Symbols[0].Value != "0" {
		t.Errorf("got %+v, %v, want the value 0", got.Hits, err)
	}
}

func TestDeleteTakesOverrides(t *testing.T) {
	root, _ := workspaceFixture(t, map[string]string{"main.tf": "data \"ex_db\" \"d\" {}\n", "z_override.tf": "data \"ex_db\" \"d\" {\n  id = 1\n}\n"})
	w := OpenWorkspace(t.Context(), root, []string{root}, []string{root}, func(string) bool { return true })
	got, err := w.Delete(Query{File: filepath.Join(root, "main.tf"), Line: 1, Column: 1 << 50})
	if err != nil || len(got.Edits) != 2 {
		t.Errorf("got %v, %v, want edits of both files", got.Edits, err)
	}
}

func TestDeleteFromOverride(t *testing.T) {
	root, _ := workspaceFixture(t, map[string]string{"main.tf": "output \"o\" {}\n", "z_override.tf": "output \"o\" {\n  value = 1\n}\n"})
	w := OpenWorkspace(t.Context(), root, []string{root}, []string{root}, func(path string) bool { return filepath.Base(path) == "z_override.tf" })
	got, err := w.Delete(Query{Selector: must(selector.Parse("output#o"))})
	if err != nil || len(got.Edits) != 2 {
		t.Errorf("got %v, %v, want edits of both files", got.Edits, err)
	}
}

func TestWrappedSource(t *testing.T) {
	for _, source := range []string{"\"./child\"", "\"${\"./child\"}\"", "(\"./child\")"} {
		root, _ := workspaceFixture(t, map[string]string{"main.tf": "module \"m\" {\n  source = " + source + "\n}\n", "child/main.tf": "output \"o\" {\n  value = 1\n}\n"})
		w := OpenWorkspace(t.Context(), root, []string{root, filepath.Join(root, "child")}, []string{root}, func(string) bool { return true })
		got, err := w.Move(filepath.Join(root, "child"), filepath.Join(root, "next"))
		if err != nil || len(got.Edits) != 1 || got.Edits[0].New != "./next" {
			t.Errorf("%s: %+v, %v", source, got.Edits, err)
		}
	}
}

func TestMoveWithSourceInOverride(t *testing.T) {
	root, _ := workspaceFixture(t, map[string]string{"main.tf": "module \"m\" {}\n", "z_override.tf": "module \"m\" {\n  source = \"./child\"\n}\n", "child/main.tf": "locals {}\n"})
	w := OpenWorkspace(t.Context(), root, []string{root, filepath.Join(root, "child")}, []string{root}, func(string) bool { return true })
	got, err := w.Move(filepath.Join(root, "child"), filepath.Join(root, "next"))
	if err != nil || len(got.Edits) != 1 || got.Edits[0].File != "z_override.tf" || got.Edits[0].New != "./next" {
		t.Errorf("%+v, %v", got.Edits, err)
	}
}
