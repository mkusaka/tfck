package lsp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestJSONAndInputIndex(t *testing.T) {
	files := map[string]any{
		"vars.tf.json":  newDocument(`{"variable":{"ports":{"type":"map(number)","nullable":false}}}`),
		"a.tfvars":      newDocument("ports = {}"),
		"b.tfvars.json": newDocument(`{"ports":{}}`),
		"main.tf":       newDocument("locals { alias = var.ports }"),
		"uses.tf.json":  newDocument(`{"resource":{"test":{"one":{"for_each":"${var.ports}","arg":"${each.value}"}}}}`),
	}
	names := slices.Sorted(maps.Keys(files))
	base := newSnapshot().With(files)
	load := func(s *snapshot) *module {
		m, err := loadModule(t.Context(), s, names)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := load(base)
	root := t.TempDir()
	request := func(m *module, name, method, at string) any {
		t.Helper()
		idx := m.files[name]
		p := params{NewName: "listeners", Position: idx.pos(strings.Index(idx.text, at) + 1)}
		if method == "definition" || method == "rename" {
			docs := map[string]*document{}
			for name, idx := range m.files {
				docs[name] = idx.document
			}
			got, code := navigateDocs(t, docs, root, name, method, p)
			if code != 0 || got == nil {
				t.Fatalf("%s %s at %s: %v", name, method, at, code)
			}
			return got
		}
		got, code := m.request("textDocument/"+method, root, name, nil, p)
		if code != 0 || got == nil {
			t.Fatalf("%s %s at %s: %v, symbols %#v", name, method, at, code, idx.symbols)
		}
		return got
	}
	for _, name := range []string{"a.tfvars", "b.tfvars.json", "uses.tf.json", "main.tf"} {
		defs := request(m, name, "definition", "ports").([]object)
		if len(defs) != 1 || defs[0]["uri"] != fileURI(filepath.Join(root, "vars.tf.json")) {
			t.Fatal("missing or incorrect input definition")
		}
		hint := request(m, name, "hover", "ports").(object)["contents"].(object)["value"].(string)
		if !strings.Contains(hint, "map of number") || !strings.Contains(hint, "nullable = false") {
			t.Fatal(hint)
		}
		if IsInput(name) {
			got := request(m, name, "completion", "ports").([]object)
			if len(got) != 1 || got[0]["label"] != "ports" {
				t.Fatal(got)
			}
		}
	}
	edits := request(m, "a.tfvars", "rename", "ports").(object)["changes"].(map[string][]object)
	if len(edits) != len(files) {
		t.Fatalf("rename touched %d of %d documents", len(edits), len(files))
	}
	for uri, items := range edits {
		doc := m.files[filepath.Base(filePath(uri))]
		if len(items) != 1 {
			t.Fatal(items)
		}
		r := items[0]["range"].(span)
		a, _ := doc.offset(r.Start, true)
		z, _ := doc.offset(r.End, true)
		if doc.text[a:z] != "ports" {
			t.Fatal(items)
		}
	}
	hover := func(m *module) any {
		return request(m, "uses.tf.json", "hover", "value").(object)["contents"].(object)["value"]
	}
	if v := hover(m); v != "each.value : number" {
		t.Fatal(v)
	}
	files["vars.tf.json"] = newDocument(`{"variable":{"ports":{"type":"map(string)"}}}`)
	edited := load(base.With(files))
	if v := hover(edited); v != "each.value : string" || v != hover(load(newSnapshot().With(files))) || hover(m) != "each.value : number" {
		t.Fatal(v)
	}
}

func TestOverrideIndex(t *testing.T) {
	files := map[string]any{
		"z-base.tf": newDocument(`variable "settings" {
 sensitive = true
 default = { public = 1 }
}
locals { value = true }
output "result" { value = var.settings }
`),
		"a_override.tf":    newDocument(`locals { value = 1 }`),
		"override.tf.json": newDocument(`{"variable":{"settings":{"default":{"hidden_override_key":"hidden_override_value"}}},"locals":{"value":"last","orphan":true}}`),
	}
	m, err := loadModule(t.Context(), newSnapshot().With(files), slices.Sorted(maps.Keys(files)))
	if err != nil {
		t.Fatal(err)
	}
	if v := m.value("local.value"); v.AsString() != "last" {
		t.Fatal("override order did not take precedence over base filenames")
	}
	if _, ok := m.lookup("local.orphan"); ok {
		t.Fatal("an unmatched override introduced a symbol")
	}
	idx := m.files["z-base.tf"]
	p := params{Position: idx.pos(strings.Index(idx.text, "var.settings") + 6)}
	got, code := m.request("textDocument/hover", t.TempDir(), "z-base.tf", nil, p)
	if code != 0 || got == nil || strings.Contains(fmt.Sprint(got), "hidden_override_") || !strings.Contains(fmt.Sprint(got), "dynamic") {
		t.Fatal("hover must retain lifetime flags from the base declaration")
	}
}

func TestFileLifecycle(t *testing.T) {
	root := t.TempDir()
	uri := func(name string) string { return fileURI(filepath.Join(root, name)) }
	run := func(steps ...object) (map[string]string, []object) {
		t.Helper()
		var input, output bytes.Buffer
		for _, step := range steps {
			body, _ := json.Marshal(step)
			fmt.Fprintf(&input, "Content-Length: %d\r\n\r\n%s", len(body), body)
		}
		var last map[string]string
		err := Serve(&input, &output, func(dir string, files map[string][]byte) []Diagnostic {
			if dir == root {
				last = map[string]string{}
				for name, src := range files {
					last[filepath.ToSlash(name)] = string(src)
				}
			}
			return []Diagnostic{{File: "a.tfvars.json", LinkInput: true, Code: "preview"}}
		})
		if err != nil {
			t.Fatal(err)
		}
		r := bufio.NewReader(&output)
		var messages []object
		for {
			b, err := readFrame(r)
			if err == io.EOF {
				break
			}
			var msg object
			if err != nil || json.Unmarshal(b, &msg) != nil || msg["error"] != nil {
				t.Fatalf("unexpected protocol frame, read error %v", err)
			}
			messages = append(messages, msg["params"].(object))
		}
		return last, messages
	}
	open := func(name, text string) object {
		return object{"method": "textDocument/didOpen", "params": object{"textDocument": object{"uri": uri(name), "text": text, "version": 1}}}
	}
	fileOp := func(method string, file object) object {
		return object{"method": "workspace/" + method, "params": object{"files": []object{file}}}
	}
	main := open("main.tf", "parent")
	child := open("child/a.tf.json", "{}")
	input := open("a.tfvars.json", `{"n":1}`)
	changeInput := object{"method": "textDocument/didChange", "params": object{"textDocument": object{"uri": uri("a.tfvars.json"), "version": 2}, "contentChanges": []change{{Range: &span{position{0, 5}, position{0, 6}}, Text: "2"}}}}
	rename := fileOp("didRenameFiles", object{"oldUri": uri("child/a.tf.json"), "newUri": uri("child/b.tf.json")})
	remove := fileOp("didDeleteFiles", object{"uri": uri("child/b.tf.json")})
	closeInput := object{"method": "textDocument/didClose", "params": object{"textDocument": object{"uri": uri("a.tfvars.json")}}}
	edited, msgs := run(main, child, input, changeInput, rename)
	fresh, _ := run(main, open("a.tfvars.json", `{"n":2}`), open("child/b.tf.json", "{}"))
	if !reflect.DeepEqual(edited, fresh) || !reflect.DeepEqual(fresh, map[string]string{"main.tf": "parent", "child/b.tf.json": "{}", "a.tfvars.json": `{"n":2}`}) {
		t.Fatal(edited, fresh)
	}
	diagnosed, cleared := false, false
	for _, params := range msgs {
		if params["uri"] == uri("a.tfvars.json") && params["version"] == float64(2) && len(params["diagnostics"].([]any)) == 1 {
			diagnosed = true
		}
		if params["uri"] == uri("child/a.tf.json") && len(params["diagnostics"].([]any)) == 0 {
			cleared = true
		}
	}
	if !diagnosed || !cleared {
		t.Fatalf("diagnosed=%t, cleared=%t", diagnosed, cleared)
	}
	deleted, _ := run(main, child, input, rename, remove, closeInput)
	if !reflect.DeepEqual(deleted, map[string]string{"main.tf": "parent"}) {
		t.Fatal(deleted)
	}
}

func checkSymbolRanges(t *testing.T, src string) {
	for _, name := range []string{"main.tf", "main.tf.json", "dev.tfvars", "dev.tfvars.json"} {
		idx := parse(name, newDocument(src))
		last := 0
		for _, s := range idx.symbols {
			if s.start < last || s.end <= s.start || s.end > len(src) || !strings.HasSuffix(s.name, "."+src[s.start:s.end]) {
				t.Fatalf("%s: invalid symbol range", name)
			}
			last = s.end
		}
	}
}

func TestRootLockOverlayIsolation(t *testing.T) {
	root := t.TempDir()
	child := filepath.Join(root, "child")
	const lock = ".terraform.lock.hcl"
	if filePath(fileURI(filepath.Join(root, lock))) == "" || filePath(fileURI(filepath.Join(root, "another.hcl"))) != "" {
		t.Fatal("lock file URI scope")
	}
	all := projects{}
	for dir, text := range map[string]string{root: "root", child: "child"} {
		w := all.get(dir)
		w.docs[lock] = newDocument(text)
		w.open[lock] = buffer{fileURI(filepath.Join(dir, lock)), 1}
		w.refresh(dir)
	}
	rev := all.overlay(root)
	if len(rev.docs) != 1 || rev.docs[lock].text != "root" {
		t.Fatal("nested lock inherited by parent")
	}
}

func TestBatchRenamePreservesBothBuffers(t *testing.T) {
	root := t.TempDir()
	all := projects{}
	uri := func(name string) string { return fileURI(filepath.Join(root, name)) }
	const a, b = "a.tf", "b.tf"
	w := all.get(root)
	for i, name := range []string{a, b} {
		w.docs[name] = newDocument(name)
		w.open[name] = buffer{uri(name), i + 1}
	}
	s := &stream{w: io.Discard}
	changes := params{Files: []fileChange{{OldURI: uri(a), NewURI: uri(b)}, {OldURI: uri(b), NewURI: uri(a)}}}
	dirs := all.fileChanges(s, "workspace/didRenameFiles", changes)
	if !dirs[root] {
		t.Fatal("rename did not schedule a refresh")
	}
	w = all[root]
	w.refresh(root)
	if w.docs[a].text != b || w.docs[b].text != a || w.open[a] != (buffer{uri(a), 2}) || w.open[b] != (buffer{uri(b), 1}) {
		t.Fatal("batched rename discarded unsaved edits")
	}
}
