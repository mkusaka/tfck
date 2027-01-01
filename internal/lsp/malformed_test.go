package lsp

import (
	"path/filepath"
	"testing"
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
