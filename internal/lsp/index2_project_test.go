package lsp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mkusaka/tfck/internal/selector"
)

func TestModuleDiscoveryAndOverlays(t *testing.T) {
	root, _ := workspaceFixture(t, map[string]string{
		"module/main.tf":                  `variable "x" { type = number }`,
		"module/override.tf":              `variable "x" { type = string }`,
		"module/.hidden.tf":               `variable "hidden" {}`,
		"module/env/one.tfvars":           `x = "text"`,
		"module/env/deep/two.tfvars":      `x = "text"`,
		"module/isolated/main.tf":         `variable "isolated" {}`,
		"module/isolated/three.tfvars":    `isolated = 1`,
		"module/.terraform/cache/main.tf": `variable "downloaded" {}`,
		"module/node_modules/pkg/main.tf": `variable "irrelevant" {}`,
		"module/ordinary.txt":             "text",
		"module/.cache/separate.tfvars":   `x = "hidden"`,
	})
	dir := filepath.Join(root, "module")
	open := projects{}
	w := open.get(dir)
	uri := "file://localhost" + strings.TrimPrefix(fileURI(filepath.Join(dir, "main.tf")), "file://")
	w.docs["main.tf"], w.open["main.tf"] = newDocument(`variable "x" { type = bool }`), buffer{uri, 1}
	w.docs["a.tf"], w.open["a.tf"] = newDocument(`variable "virtual" {}`), buffer{fileURI(filepath.Join(dir, "a.tf")), 1}
	p := open.project(t.Context(), []string{dir})
	m := p.module(dir)
	want := []string{"a.tf", "main.tf", "override.tf", filepath.Join("env", "one.tfvars"), filepath.Join("env", "deep", "two.tfvars")}
	if !slices.Equal(m.names, want) {
		t.Fatalf("module files: %v, want %v", m.names, want)
	}
	if got := m.describe(m.files["main.tf"], 0, "var.x").FriendlyName(); got != "string" {
		t.Fatalf("override type: %s", got)
	}
	q := at(t, p, dir, "main.tf", `"x`)
	q.Context.IncludeDeclaration = true
	result, code := p.navigate("textDocument/references", dir, "main.tf", q)
	var locs []string
	for _, item := range asObjects(result) {
		locs = append(locs, item["uri"].(string))
	}
	if code != 0 || len(locs) != 4 || locs[0] != uri {
		t.Fatalf("references: %v (%d)", locs, code)
	}
	virtual := filepath.Join(root, "editor-only")
	open.get(virtual).open["new.tf"] = buffer{fileURI(filepath.Join(virtual, "new.tf")), 1}
	if got := open.project(t.Context(), []string{dir}).directories(); !slices.Equal(got, []string{virtual, dir, filepath.Join(dir, "isolated")}) {
		t.Fatalf("walk: %v", got)
	}
	w.refresh(dir)
	if len(w.docs) != 3 || w.docs["main.tf"].text != `variable "x" { type = bool }` {
		t.Fatalf("refresh lost overlay or loaded an extra file: %v", w.docs)
	}
}

func TestRenameScopeAndState(t *testing.T) {
	files := map[string]string{
		"a/main.tf": `output "x" { value = 1 }
output "other" { value = 2 }
ephemeral "kind_token" "item" {}
action "kind_run" "item" {}
`,
		"a/more.tf.json": `{"variable":{"sample":{}}}`,
		"b/main.tf":      `output "x" { value = 3 }`,
		"main.tf": `module "a" { source = "./a" }
module "b" { source = "./b" }
module "registry" { source = "git::https://example.invalid/a/b" }
module "nonregistry" { source = "vendor/example/UPPER" }
locals {
  x = module.a.x
  y = module.a.other
  b = module.b.x
}
`,
		".terraform/modules/copied/main.tf": `variable "x" {}`,
	}
	root, p := workspaceFixture(t, files)
	for _, tc := range []struct {
		file, old, want string
		external        bool
	}{
		{"a/main.tf", `"x`, `module.a.renamed`, true},
		{"a/main.tf", `"item`, `ephemeral "kind_token" "renamed"`, false},
		{"a/more.tf.json", `"sample`, `"variable":{"renamed":{}}`, false},
	} {
		dir, name := filepath.Dir(filepath.Join(root, tc.file)), filepath.Base(tc.file)
		q := at(t, p, root, tc.file, tc.old)
		q.NewName = "renamed"
		edit, code := p.navigate("textDocument/rename", dir, name, q)
		updated := changed(t, root, files, edit)
		target := tc.file
		if tc.external {
			target = "main.tf"
		}
		if code != 0 || !strings.Contains(updated[target], tc.want) || strings.Contains(updated[tc.file], "moved {") || updated["b/main.tf"] != "" {
			t.Fatalf("rename %s %q: %v (%d)", tc.file, tc.old, updated, code)
		}
		if tc.external && (!strings.Contains(updated[target], "module.a.other") || !strings.Contains(updated[target], "module.b.x")) {
			t.Fatal(updated[target])
		}
	}
	dir := filepath.Join(root, "a")
	q := at(t, p, root, "a/main.tf", `"kind_run" "item`)
	q.NewName = "renamed"
	edit, _ := p.navigate("textDocument/rename", dir, "main.tf", q)
	if got := changed(t, root, files, edit)["a/main.tf"]; !strings.Contains(got, `action "kind_run" "renamed"`) || strings.Contains(got, "moved {") {
		t.Fatalf("action rename: %s", got)
	}
	download := filepath.Join(root, ".terraform", "modules", "copied")
	q = at(t, p, root, ".terraform/modules/copied/main.tf", `"x`)
	if got, _ := p.navigate("textDocument/prepareRename", download, "main.tf", q); got != nil {
		t.Fatal("prepared to edit downloaded module")
	}
	links := p.links(root, "main.tf")
	if len(links) != 2 {
		t.Fatalf("linked a non-registry source: %v", links)
	}
	q = at(t, p, root, "main.tf", "module.a.")
	if got, _ := p.navigate("textDocument/references", root, "main.tf", q); len(asObjects(got)) != 1 {
		t.Fatalf("references missed module output at its start: %v", got)
	}
	q = at(t, p, root, "main.tf", `"./a`)
	if got, _ := p.navigate("textDocument/definition", root, "main.tf", q); len(asObjects(got)) != 1 {
		t.Fatalf("module main.tf at index zero: %v", got)
	}
}

func TestWorkspacePathsAndOperations(t *testing.T) {
	root, _ := workspaceFixture(t, map[string]string{"real/a.tf": "", "plain.txt": "", "real/only.tfvars": ""})
	real, alias := filepath.Join(root, "real"), filepath.Join(root, "alias")
	if err := os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}
	if got := resolvedDir(filepath.Join(alias, "missing", "deep")); got != filepath.Join(resolvedDir(real), "missing", "deep") {
		t.Fatalf("missing descendant: %s", got)
	}
	all := projects{}
	w := all.get(real)
	path := filepath.Join(real, "a.tf")
	uri := fileURI(path)
	w.open["a.tf"], w.docs["a.tf"] = buffer{uri, 1}, newDocument("unsaved")
	if rev := all.overlay(real); len(rev.docs) != 1 {
		t.Fatalf("root duplicated: %v", rev.docs)
	}
	aliasW := all.get(alias)
	aliasW.open["a.tf"], aliasW.docs["a.tf"] = buffer{fileURI(filepath.Join(alias, "a.tf")), 1}, newDocument("alias")
	if rev := all.overlay(real); len(rev.linked) != 0 || rev.docs["a.tf"].text != "unsaved" {
		t.Fatalf("aliased root duplicated: %v", rev.docs)
	}
	s := &stream{w: io.Discard}
	w.docs["only.tfvars"] = newDocument("on disk")
	if d, _ := all.closeFile(s, filepath.Join(real, "only.tfvars")); d != nil || w.docs["only.tfvars"] == nil {
		t.Fatal("closed a document with no buffer")
	}
	for _, tc := range []struct {
		from, to string
		want     map[string]bool
	}{
		{uri, uri, map[string]bool{real: true}},
		{"", uri, map[string]bool{real: true}},
		{fileURI(filepath.Join(real, "only.tfvars")), fileURI(filepath.Join(root, "plain.txt")), map[string]bool{real: false}},
		{fileURI(filepath.Join(real, "only.tfvars")), fileURI(filepath.Join(real, "new.tfvars")), map[string]bool{real: false}},
		{fileURI(filepath.Join(real, "unknown")), fileURI(real), map[string]bool{real: true}},
	} {
		got := all.fileChanges(s, "workspace/didRenameFiles", params{Files: []fileChange{{OldURI: tc.from, NewURI: tc.to}}})
		if !reflect.DeepEqual(got, tc.want) || w.docs["a.tf"].text != "unsaved" || len(w.open) != 1 {
			t.Fatalf("rename %q to %q: %v, %v", tc.from, tc.to, got, w.open)
		}
	}
}

func TestWorkspaceSearchLimit(t *testing.T) {
	var source strings.Builder
	for i := range 502 {
		fmt.Fprintf(&source, "variable \"field_%03d\" {}\n", i)
	}
	root, p := workspaceFixture(t, map[string]string{"main.tf": source.String(), "other.tf": "variable \"other\" {}"})
	got := p.search("FIELD_")
	if len(got) != 500 || got[0]["name"] != "var.field_000" || got[499]["name"] != "var.field_499" {
		t.Fatalf("bounded search returned %d symbols", len(got))
	}
	sel := must(selector.Parse("variable"))
	w := OpenWorkspace(t.Context(), root, []string{root}, []string{root}, func(path string) bool { return filepath.Base(path) == "other.tf" })
	for _, query := range []Query{{Selector: sel}, {All: true}} {
		hits, err := w.Select(query, true)
		if err != nil || len(hits.Hits) != 1 || hits.Hits[0].Symbols[0].Name != "other" {
			t.Fatalf("file filter: %v, %v", hits.Hits, err)
		}
	}
	if v, code := p.navigate("textDocument/references", root, "main.tf", params{Position: position{0, 0}}); v != nil || code != 0 {
		t.Fatalf("reference outside a name: %v, %d", v, code)
	}
}

func TestEditorQueries(t *testing.T) {
	const source = `variable "shape" { type = string }
output "answer" { value = 42 }
resource "thing" "item" {
  count = 2
  x = count.index
}
locals { y = local.missing }
`
	const input = "shape = \"text\"\n"
	doc := newDocument(source)
	vars := newDocument(input)
	m := must(loadModule(t.Context(), newSnapshot().With(map[string]any{"main.tf": doc, "a.tfvars": vars}), []string{"a.tfvars", "main.tf"}))
	for _, tc := range []struct {
		name, needle, want string
		edge               int
	}{
		{"main.tf", "shape", "var.shape : string", 0}, {"main.tf", "shape", "var.shape : string", 5},
		{"main.tf", "answer", "output.answer : number", 0}, {"main.tf", "answer", "output.answer : number", 6},
		{"main.tf", "item", "", 2}, {"a.tfvars", "shape", "var.shape : string", 0}, {"a.tfvars", "shape", "var.shape : string", 5},
	} {
		d := m.files[tc.name].document
		i := strings.Index(d.text, tc.needle)
		got, code := m.request("textDocument/hover", ".", tc.name, nil, params{Position: d.pos(i + tc.edge)})
		if code != 0 {
			t.Fatalf("hover returned %d", code)
		}
		if tc.want == "" {
			if got != nil {
				t.Errorf("unexpected hover: %v", got)
			}
			continue
		}
		if got == nil || got.(object)["range"] != d.extent(i, i+len(tc.needle)) || !strings.HasPrefix(got.(object)["contents"].(object)["value"].(string), tc.want) {
			t.Errorf("hover %q: %v", tc.needle, got)
		}
	}
	if got := m.completion(parse("a.tfvars", newDocument("sha")), 3); !reflect.DeepEqual(got, []object{{"label": "shape", "detail": "nullable, required input"}}) {
		t.Errorf("input key completion: %v", got)
	}
	root, p := workspaceFixture(t, map[string]string{"main.tf": source})
	for _, method := range []string{"textDocument/definition", "textDocument/references", "textDocument/prepareRename"} {
		q := at(t, p, root, "main.tf", "count.")
		got, code := p.navigate(method, root, "main.tf", q)
		if code != 0 || (got != nil) != (method == "textDocument/definition") {
			t.Errorf("%s on count.index: %v (%d)", method, got, code)
		}
	}
	const one = "resource \"example\" \"r\" {\n  feature = f\n}\n"
	d := newDocument(one)
	q := params{Position: d.pos(strings.Index(one, "= f") + 3)}
	called := 0
	completer := func(dir string, files map[string][]byte, kind string, labels, path []string) []Argument {
		called++
		if dir != root || kind != "resource" || !slices.Equal(labels, []string{"example", "r"}) || len(path) != 0 || strings.Contains(string(files["live.tf"]), "feature = f") || string(files["other.tf"]) != "keep" {
			t.Errorf("wrong completion view: %v %q %q %v %v", files, dir, kind, labels, path)
		}
		return []Argument{{Name: "feature", Type: "bool"}}
	}
	overlay := func() map[string][]byte { return map[string][]byte{"live.tf": []byte(one), "other.tf": []byte("keep")} }
	for _, tc := range []struct {
		method, name string
		overlay      func() map[string][]byte
	}{
		{"textDocument/hover", "live.tf", overlay}, {"textDocument/completion", "live.tf.json", overlay}, {"textDocument/completion", "live.tf", nil},
	} {
		if got, whole := completeArgument(completer, tc.method, root, tc.name, d, q, tc.overlay); got != nil || whole {
			t.Errorf("unexpected argument completion: %v", got)
		}
	}
	if got, _ := completeArgument(completer, "textDocument/completion", root, "live.tf", d, q, overlay); len(got) != 1 || got[0]["label"] != "false" || called != 1 {
		t.Fatalf("argument completion: %v (%d calls)", got, called)
	}
}

func TestTransportReleasesReader(t *testing.T) {
	for _, closable := range []bool{true, false} {
		t.Run(fmt.Sprint(closable), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r, w := io.Pipe()
			defer w.Close()
			reader := &index2ObservedReader{PipeReader: r, started: make(chan struct{}), returned: make(chan struct{})}
			var input io.Reader = reader
			if !closable {
				input = struct{ io.Reader }{reader}
			}
			done := make(chan error, 1)
			go func() { done <- ServeContext(ctx, input, io.Discard, nil) }()
			<-reader.started
			cancel()
			select {
			case err := <-done:
				if err != context.Canceled {
					t.Errorf("interruption: %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("interrupted server could not return")
			}
			if !closable {
				w.Close()
			}
			select {
			case <-reader.returned:
			case <-time.After(time.Second):
				t.Fatal("interrupted server left its reader blocked")
			}
		})
	}
	var out bytes.Buffer
	if err := Serve(strings.NewReader("Content-Length: 1\r\n\r\n{"), &out, nil); err != nil || strings.Count(out.String(), "Content-Length:") != 1 || !strings.Contains(out.String(), "-32700") {
		t.Errorf("malformed frame response: %s (%v)", out.String(), err)
	}
}

type index2ObservedReader struct {
	*io.PipeReader
	started, returned chan struct{}
}

func (r *index2ObservedReader) Read(b []byte) (int, error) {
	close(r.started)
	defer close(r.returned)
	return r.PipeReader.Read(b)
}

func TestEditorRefreshAndCapabilities(t *testing.T) {
	root, _ := workspaceFixture(t, map[string]string{"a.tf": `variable "a" {}`, "b.tf": `variable "before" {}`, ".hidden.tf": `variable "hidden" {}`})
	path := filepath.Join(root, "a.tf")
	ctx := t.Context()
	s := &server{ctx: ctx, stream: &stream{w: io.Discard, publications: map[string]diagnosticPublication{}}, folders: map[string]bool{}, workspaces: projects{}}
	data := object{"rootUri": fileURI(root), "workspaceFolders": []object{{"uri": "untitled:wrong"}}, "capabilities": object{"textDocument": object{"publishDiagnostics": object{"relatedInformation": true}}}}
	s.session(message{Method: "initialize", ID: json.RawMessage(`1`), Params: must(json.Marshal(data))})
	if len(s.folders) != 0 || !s.relatedInformation {
		t.Fatalf("explicit folders or related diagnostics ignored: %v", s.folders)
	}
	s.session(message{Method: "initialize", ID: json.RawMessage(`2`), Params: must(json.Marshal(object{}))})
	if len(s.folders) != 0 {
		t.Fatal("added an absent root")
	}
	var p params
	p.TextDocument.URI, p.TextDocument.Version, p.TextDocument.Text = fileURI(path), 2, `variable "overlay" {}`
	s.documentChanged("textDocument/didOpen", path, p)
	s.work.Wait()
	w := s.workspaces[root]
	if len(w.docs) != 2 {
		t.Fatalf("refresh loaded hidden files: %v", w.docs)
	}
	p.ContentChanges = []change{{Text: "stale"}}
	s.documentChanged("textDocument/didChange", path, p)
	s.documentChanged("textDocument/didChange", filepath.Join(root, "b.tf"), p)
	s.work.Wait()
	if w.docs["a.tf"].text != `variable "overlay" {}` || w.docs["b.tf"].text != `variable "before" {}` {
		t.Fatalf("accepted same-version or unopened-buffer edit: %v", w.docs)
	}
	if err := os.WriteFile(filepath.Join(root, "b.tf"), []byte(`variable "after" {}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s.documentChanged("textDocument/didSave", path, p)
	s.work.Wait()
	if w.docs["b.tf"].text != `variable "after" {}` {
		t.Fatal("save did not reload siblings")
	}
	p.TextDocument.URI = fileURI(filepath.Join(root, "b.tf"))
	p.TextDocument.Text = ""
	s.documentChanged("textDocument/didOpen", filepath.Join(root, "b.tf"), p)
	s.work.Wait()
	s.documentChanged("textDocument/didClose", filepath.Join(root, "b.tf"), p)
	s.work.Wait()
	if w.docs["b.tf"].text != `variable "after" {}` {
		t.Fatal("close did not restore disk source")
	}
	s.documentChanged("textDocument/didClose", path, p)
	s.work.Wait()
	if len(s.workspaces) != 0 {
		t.Fatal("closed workspace retained")
	}
}

// The source of a call can be in an override file, apart from its arguments.
func TestRenameWithSourceInOverride(t *testing.T) {
	root, p := workspaceFixture(t, map[string]string{
		"main.tf":           "module \"m\" {\n  size = 3\n}\noutput \"o\" {\n  value = module.m.out\n}\n",
		"z_override.tf":     "module \"m\" {\n  source = \"./child\"\n}\n",
		"child/main.tf":     "variable \"size\" {}\noutput \"out\" {\n  value = var.size\n}\n",
		"elsewhere/main.tf": "module \"m\" {\n  size = 3\n}\n",
	})
	for symbol, want := range map[string]int{`"size`: 3, `"out`: 2} {
		q := at(t, p, root, "child/main.tf", symbol)
		q.NewName = "other"
		edit, code := p.navigate("textDocument/rename", filepath.Join(root, "child"), "main.tf", q)
		got := 0
		if edit != nil {
			for _, changes := range edit.(object)["changes"].(map[string][]object) {
				got += len(changes)
			}
		}
		if got != want {
			t.Errorf("%s: %d edits, want %d: %v (%d)", symbol, got, want, edit, code)
		}
	}
}
