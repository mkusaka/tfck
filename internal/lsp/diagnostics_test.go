package lsp

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRelatedDiagnosticPositions(t *testing.T) {
	root := t.TempDir()
	const file = "main.tf"
	const input = "sample.inputs"
	if err := os.WriteFile(filepath.Join(root, input), []byte("😀invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	w := workspace{open: map[string]buffer{file: {fileURI(filepath.Join(root, file)), 1}}, docs: map[string]*document{file: newDocument("a😀bc")}}
	d := Diagnostic{ID: "example", Certainty: "definite", File: input, LinkInput: true, Line: 1, Column: 2, EndLine: 1, EndColumn: 9, Related: []Location{{file, 1, 3, 1, 4}, {file, 1, 4, 1, 5}}}
	name, item := w.render(root, d, true)
	if name != file || item["range"] != (span{position{0, 3}, position{0, 4}}) || item["data"].(object)["relocated"] != true {
		t.Fatal("wrong anchor")
	}
	links := item["relatedInformation"].([]object)
	if len(links) != 2 || links[0]["location"].(object)["range"] != (span{position{0, 2}, position{0, 9}}) {
		t.Fatal("incorrect original location")
	}
	if _, item := w.render(root, d, false); item["relatedInformation"] != nil {
		t.Fatal("client did not opt into related locations")
	}
	d.File = "../outside.inputs"
	d.LinkInput = false
	_, item = w.render(root, d, true)
	if len(item["relatedInformation"].([]object)) != 1 {
		t.Fatal("unexpected external URI")
	}
}

func TestInputScope(t *testing.T) {
	root := t.TempDir()
	if !CanLinkInput(root, "sample.inputs", []string{"sample.inputs"}, false) || !CanLinkInput(root, "inputs.auto.tfvars", nil, true) {
		t.Fatal("missing permitted local input")
	}
	for _, name := range []string{"outside.inputs", "../outside.inputs", "a\\b", "a:b", "x\ny"} {
		if CanLinkInput(root, name, []string{"../outside.inputs"}, true) {
			t.Fatal("unexpected input link")
		}
	}
	outside := filepath.Join(t.TempDir(), "inputs")
	if err := os.WriteFile(outside, []byte("value"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "test.inputs")); err == nil && inputDocument(root, "test.inputs") != nil {
		t.Fatal("followed a symlink")
	}
}

func TestExternalInputWithSameBasename(t *testing.T) {
	w := workspace{
		docs: map[string]*document{"main.tf": newDocument("var.x"), "dev.tfvars": newDocument("x=1")},
		open: map[string]buffer{"main.tf": {}, "dev.tfvars": {}},
	}
	d := Diagnostic{File: "dev.tfvars", Related: []Location{{File: "main.tf"}}}
	if name, item := w.render(t.TempDir(), d, true); name != "main.tf" || item["relatedInformation"] != nil {
		t.Fatal(name, item)
	}
	d.LinkInput = true
	if name, _ := w.render(t.TempDir(), d, true); name != "dev.tfvars" {
		t.Fatal(name)
	}
}

func TestInputPathSeparators(t *testing.T) {
	root := t.TempDir()
	const name = "example.tfvars"
	for _, path := range []string{"." + string(filepath.Separator) + name, "./" + name, filepath.ToSlash(filepath.Join(root, name))} {
		if !CanLinkInput(root, name, []string{path}, false) {
			t.Fatal("local input not linked")
		}
	}
}
