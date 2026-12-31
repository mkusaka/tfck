package lsp

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExternalModuleURIUsesResolvedRoot(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "envs", "prod")
	child := filepath.Join(base, "modules", "child")
	for _, dir := range []string{root, child} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(base, "shortcut")
	if err := os.Symlink(root, alias); err != nil {
		t.Skip("symlinks unavailable")
	}
	all := projects{}
	all.get(alias)
	w := all.get(child)
	uri := fileURI(filepath.Join(child, "main.tf"))
	w.open["main.tf"] = buffer{uri, 1}
	w.docs["main.tf"] = newDocument("unsaved")
	revision := all.overlay(alias)
	revision.folders = []string{base}
	const file = "../../modules/child/main.tf"
	if got := string(revision.files()[file]); got != "unsaved" {
		t.Fatalf("real module overlay not found: %q", got)
	}
	sets := revision.diagnosticSets(t.Context(), alias, []Diagnostic{{File: file, ModuleCall: Location{File: "main.tf"}}}, false)
	if set := sets[uri]; set.version == nil || *set.version != 1 || len(set.items) != 1 {
		t.Fatal(sets)
	}
}
