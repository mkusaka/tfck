package lsp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestUTF16(t *testing.T) {
	d := newDocument("a😀b\r\n漢字")
	if _, ok := d.offset(position{0, 2}, true); ok {
		t.Fatal("split surrogate accepted")
	}
	if d.pos(5) != (position{0, 3}) || d.pos(8) != (position{1, 0}) {
		t.Fatal(d.lines)
	}
	got, ok := d.apply([]change{{&span{position{0, 1}, position{0, 3}}, "語"}, {&span{position{1, 0}, position{1, 2}}, "!"}})
	if !ok || got.text != "a語b\r\n!" || d.text == got.text {
		t.Fatal(got)
	}
	r := d.diagnostic(Diagnostic{Line: 1, Column: 3, EndLine: 1, EndColumn: 4})
	if r != (span{position{0, 3}, position{0, 4}}) {
		t.Fatal(r)
	}
}
func TestByteRangesInsideRunes(t *testing.T) {
	d := newDocument("a😀é\r\nb")
	for _, tc := range []struct {
		a, b int
		want span
	}{
		{2, 4, span{position{0, 1}, position{0, 1}}},
		{5, 6, span{position{0, 3}, position{0, 3}}},
		{5, 7, span{position{0, 3}, position{0, 4}}},
		{8, 6, span{position{0, 4}, position{0, 4}}},
		{-1, 30, span{position{0, 0}, position{1, 1}}},
	} {
		if got := d.extent(tc.a, tc.b); got != tc.want {
			t.Errorf("extent(%d, %d) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func FuzzPosition(f *testing.F) {
	f.Add("🐧a\r\nb")
	f.Add("a\rb\nc")
	for _, s := range []string{`{"variable":{"ports":{"type":"map(number)"}}}`, `{"locals":{"a":"😀 ${var.target}","b":"\\n${var.x}"}}`, `{"variable":`, `{"a":1}`, "locals { x=var.y }"} {
		f.Add(s)
	}
	f.Add("module \"m\" {\n  dynamic \"x\" {\n    content {\n      é\n    }\n  }\n}")
	f.Fuzz(func(t *testing.T, text string) {
		if !utf8.ValidString(text) || len(text) > 2048 {
			return
		}
		checkSymbolRanges(t, text)
		for i := 0; i <= len(text); i += 1 + len(text)/8 {
			if site, ok := argumentAt(text, i); ok && len(site.text) != len(text) {
				t.Fatal("completion moved source positions")
			}
		}
		d := newDocument(text)
		for i, c := range text {
			if c == '\n' && i > 0 && text[i-1] == '\r' {
				continue
			}
			if p, ok := d.offset(d.pos(i), true); !ok || p != i {
				t.Fatal(i, p)
			}
		}
	})
}
func TestEditorDoesNotExposeMarkedTypeKeys(t *testing.T) {
	const source = `variable "once" {
  ephemeral = true
  default = "hidden_ephemeral_key"
}
variable "secret" {
  sensitive = true
  default = "hidden_sensitive_key"
}
locals {
  marked = sensitive({ ("hidden_marked_key") = true })
  ephemeral = { (var.once) = true }
  protected = { (var.secret) = true }
  ordinary = { visible_key = true }
}
output "one" { value = local.marked }
output "two" { value = local.ephemeral }
output "three" { value = local.protected }
output "four" { value = local.ordinary }
`
	d := newDocument(source)
	s := newSnapshot().With(map[string]any{"main.tf": d})
	m, err := loadModule(t.Context(), s, []string{"main.tf"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"local.marked", "local.ephemeral", "local.protected", "local.ordinary"} {
		i := strings.Index(source, name)
		hover, _ := m.request("textDocument/hover", ".", "main.tf", nil, params{Position: d.pos(i + len(name))})
		// Request member completion at the same expression with a trailing dot.
		completion, _ := m.request("textDocument/completion", ".", "main.tf", nil, params{Position: d.pos(i + len(name))})
		members := m.completion(parse("main.tf", newDocument(name+".")), len(name)+1)
		for _, result := range []any{hover, completion, members} {
			encoded, err := json.Marshal(result)
			if err != nil || strings.Contains(string(encoded), "hidden_") {
				t.Fatalf("editor exposed marked keys for %s: %s (%v)", name, encoded, err)
			}
		}
		if name == "local.ordinary" {
			encoded, _ := json.Marshal(members)
			if !strings.Contains(string(encoded), "visible_key") {
				t.Fatal("unmarked member missing from completion")
			}
		}
	}
}

func TestNavigation(t *testing.T) {
	a := newDocument("variable \"items\" { type = map(object({ port = number })) }\nlocals { alias = var.items }")
	b := newDocument("resource \"demo\" \"example\" {\n for_each = local.alias\n name = each.value.port\n}")
	names := []string{"a.tf", "b.tf"}
	s := newSnapshot().With(map[string]any{"a.tf": a, "b.tf": b})
	m, e := loadModule(t.Context(), s, names)
	if e != nil {
		t.Fatal(e)
	}
	var p params
	request := func(method string) any {
		if method != "hover" && method != "completion" {
			v, code := navigateDocs(t, map[string]*document{"a.tf": a, "b.tf": b}, t.TempDir(), "b.tf", method, p)
			if code != 0 {
				t.Fatalf("%s failed", method)
			}
			return v
		}
		v, code := m.request("textDocument/"+method, t.TempDir(), "b.tf", nil, p)
		if code != 0 {
			t.Fatalf("%s failed", method)
		}
		return v
	}
	p.Position = b.pos(strings.Index(b.text, "alias") + 1)
	if len(request("definition").([]object)) != 1 || len(request("references").([]object)) != 1 {
		t.Fatal("locations")
	}
	p.NewName = "servers"
	if len(request("rename").(object)["changes"].(map[string][]object)) != 2 {
		t.Fatal("rename")
	}
	p.Position = b.pos(strings.Index(b.text, "port"))
	if got := request("hover").(object)["contents"].(object)["value"]; got != "each.value.port : number" {
		t.Fatal(got)
	}
	if got := request("completion").([]object); len(got) != 1 || got[0]["label"] != "port" {
		t.Fatal(got)
	}
	edited := newDocument(strings.ReplaceAll(b.text, ".port", "."))
	edits := map[string]any{"a.tf": a, "b.tf": edited}
	next, err := loadModule(t.Context(), s.With(edits), names)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := loadModule(t.Context(), newSnapshot().With(edits), names)
	if err != nil {
		t.Fatal(err)
	}
	if m.files["a.tf"] != next.files["a.tf"] || m.files["b.tf"] == next.files["b.tf"] {
		t.Fatal("incorrect reuse")
	}
	pos := strings.Index(edited.text, "value.") + len("value.")
	got := next.completion(next.files["b.tf"], pos)
	if !reflect.DeepEqual(got, fresh.completion(fresh.files["b.tf"], pos)) || !reflect.DeepEqual(got, []object{{"label": "port"}}) {
		t.Fatal(got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, e := loadModule(ctx, s, names); e != context.Canceled {
		t.Fatal(e)
	}
}
func TestServe(t *testing.T) {
	root := t.TempDir()
	uri := fileURI(filepath.Join(root, "main.tf"))
	if e := os.WriteFile(filepath.Join(root, "vars.tf"), []byte("variable \"name\" {}"), 0600); e != nil {
		t.Fatal(e)
	}
	var input, output bytes.Buffer
	send := func(method string, id any, p object) {
		m := object{"jsonrpc": "2.0", "method": method, "params": p}
		if id != nil {
			m["id"] = id
		}
		b, _ := json.Marshal(m)
		fmt.Fprintf(&input, "Content-Length: %d\r\n\r\n%s", len(b), b)
	}
	send("initialize", 1, object{})
	send("textDocument/didOpen", nil, object{"textDocument": object{"uri": uri, "version": 1, "text": "locals { x = var.nam }"}})
	send("textDocument/didChange", nil, object{"textDocument": object{"uri": uri, "version": 2}, "contentChanges": []change{{&span{position{0, 20}, position{0, 20}}, "e"}}})
	send("textDocument/didChange", nil, object{"textDocument": object{"uri": uri, "version": 1}, "contentChanges": []change{{Text: ""}}})
	send("textDocument/definition", 2, object{"textDocument": object{"uri": uri}, "position": position{0, 18}})
	err := Serve(&input, &output, func(dir string, files map[string][]byte) []Diagnostic {
		if dir != root || len(files) != 2 {
			t.Error("module overlay")
		}
		return []Diagnostic{{File: "main.tf", Message: "Example", Code: "example"}}
	})
	if err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(&output)
	found, diagnosed := false, false
	for {
		frame, e := readFrame(r)
		if e == io.EOF {
			break
		}
		if e != nil {
			t.Fatal(e)
		}
		var v object
		if json.Unmarshal(frame, &v) != nil || v["error"] != nil {
			t.Fatal(string(frame))
		}
		if v["id"] == float64(2) {
			found = len(v["result"].([]any)) == 1
		}
		if v["method"] == "textDocument/publishDiagnostics" && v["params"].(object)["version"] == float64(2) {
			diagnosed = true
		}
	}
	if !found || !diagnosed {
		t.Fatal(found, diagnosed)
	}
}
func TestCycle(t *testing.T) {
	d := newDocument("locals {\n a = local.b\n b = local.a\n}")
	s := newSnapshot().With(map[string]any{"a.tf": d})
	m, e := loadModule(t.Context(), s, []string{"a.tf"})
	if e != nil || m.value("local.a").IsKnown() {
		t.Fatal(e)
	}
}
func BenchmarkModuleEdit(b *testing.B) {
	edits := map[string]any{}
	var names []string
	for i := range 100 {
		n := fmt.Sprintf("file%d.tf", i)
		names = append(names, n)
		edits[n] = newDocument(fmt.Sprintf("locals { item%d = %d }", i, i))
	}
	s := newSnapshot().With(edits)
	_, _ = loadModule(b.Context(), s, names)
	b.ReportAllocs()
	for b.Loop() {
		s = s.With(map[string]any{names[0]: newDocument("locals { item0 = 2 }")})
		_, _ = loadModule(b.Context(), s, names)
	}
}

func TestRefreshKeepsOverlaysIsolated(t *testing.T) {
	roots := []string{t.TempDir(), t.TempDir()}
	modules := make([]workspace, len(roots))
	for i, root := range roots {
		w := &modules[i]
		const name = "main.tf"
		w.open = map[string]buffer{name: {fileURI(filepath.Join(root, name)), 1}}
		w.docs = map[string]*document{name: newDocument(fmt.Sprintf("locals { item = %d }", i))}
		for _, n := range []string{name, "old.tf"} {
			if err := os.WriteFile(filepath.Join(root, n), []byte("variable \"old\" {}"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		w.refresh(root)
		w.commit()
	}
	old := modules[0].snap
	if err := os.Rename(filepath.Join(roots[0], "old.tf"), filepath.Join(roots[0], "new.tf")); err != nil {
		t.Fatal(err)
	}
	modules[0].refresh(roots[0])
	modules[0].commit()
	if modules[0].docs["old.tf"] != nil || modules[0].docs["new.tf"] == nil || modules[1].docs["old.tf"] == nil || modules[1].docs["new.tf"] != nil {
		t.Fatal("module isolation")
	}
	if err := os.Remove(filepath.Join(roots[0], "new.tf")); err != nil {
		t.Fatal(err)
	}
	modules[0].refresh(roots[0])
	modules[0].commit()
	if len(modules[0].docs) != 1 || modules[0].docs["main.tf"].text != "locals { item = 0 }" {
		t.Fatal("lost overlay")
	}
	if _, err := loadModule(t.Context(), old, []string{"main.tf", "old.tf"}); err != nil {
		t.Fatal(err)
	}
}

type frameSink chan string

func (out frameSink) Write(b []byte) (int, error) { out <- string(b); return len(b), nil }

func TestCancelSupersededDiagnostics(t *testing.T) {
	root := t.TempDir()
	uri := fileURI(filepath.Join(root, "main.tf"))
	r, w := io.Pipe()
	defer r.Close()
	defer w.Close()
	started := make(chan struct{})
	done := make(chan error, 1)
	output := make(frameSink, 2)
	go func() {
		done <- ServeContext(t.Context(), r, output, func(ctx context.Context, _ string, files map[string][]byte) []Diagnostic {
			if string(files["main.tf"]) == "old" {
				close(started)
				<-ctx.Done()
				return []Diagnostic{{File: "main.tf", Message: "stale"}}
			}
			return []Diagnostic{{File: "main.tf", Message: "current"}}
		})
	}()
	send := func(method string, p object) {
		t.Helper()
		b, _ := json.Marshal(object{"jsonrpc": "2.0", "method": method, "params": p})
		if _, err := fmt.Fprintf(w, "Content-Length: %d\r\n\r\n%s", len(b), b); err != nil {
			t.Fatal(err)
		}
	}
	send("textDocument/didOpen", object{"textDocument": object{"uri": uri, "version": 1, "text": "old"}})
	<-started
	send("textDocument/didChange", object{"textDocument": object{"uri": uri, "version": 2}, "contentChanges": []change{{Text: "new"}}})
	current := <-output
	send("exit", nil)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if strings.Contains(current, "stale") || !strings.Contains(current, "current") || len(output) > 0 {
		t.Fatal("stale publication")
	}
}

func TestEachAssignments(t *testing.T) {
	for _, tc := range []struct{ expr, attr, want string }{
		{"toset([\"a\",\"b\"])", "value", "string"},
		{"tomap({x = {count = 3}})", "value.count", "number"},
		{"{x = 1, y = false}", "key", "string"},
		{"{x = 1, y = false}", "value", "dynamic"},
	} {
		t.Run(tc.expr+tc.attr, func(t *testing.T) {
			source := "resource \"demo\" \"instance\" {\n for_each = " + tc.expr + "\n item = each." + tc.attr + "\n}"
			s := newSnapshot().With(map[string]any{"main.tf": newDocument(source)})
			m, err := loadModule(t.Context(), s, []string{"main.tf"})
			if err != nil {
				t.Fatal(err)
			}
			typ := m.describe(m.files["main.tf"], strings.Index(source, "item ="), "each."+tc.attr)
			if typ.FriendlyName() != tc.want {
				t.Fatal(typ.FriendlyName())
			}
		})
	}
}

func TestRenameAvoidsStringsAndShadowing(t *testing.T) {
	d := newDocument("locals {\n key = 1\n text = \"local.key\"\n shadow = [for local in [] : local.key]\n ref = local.key\n}")
	docs := map[string]*document{"main.tf": d}
	p := params{Position: position{1, 2}, NewName: "next"}
	root := t.TempDir()
	result, code := navigateDocs(t, docs, root, "main.tf", "rename", p)
	if code != 0 {
		t.Fatal(code)
	}
	if edits := result.(object)["changes"].(map[string][]object)[fileURI(filepath.Join(root, "main.tf"))]; len(edits) != 2 {
		t.Fatal(edits)
	}
	p.NewName = "ref"
	if _, code := navigateDocs(t, docs, root, "main.tf", "rename", p); code != -32602 {
		t.Fatal(code)
	}
}

func TestVariableHints(t *testing.T) {
	source := `variable "required" {
 type = string
 nullable = false
 default = "private-example"
}
variable "maybe" {
 type = number
 default = 7
}
variable "cfg" {
 type = object({
  enabled = optional(bool, true)
  description = optional(string)
  nested = optional(object({ n = optional(number, 9) }))
 })
}
locals {
 a = var.required
 b = var.maybe
 c = var.cfg.enabled
 d = var.cfg.description
 e = var.cfg.nested.n
}`
	d := newDocument(source)
	s := newSnapshot().With(map[string]any{"main.tf": d})
	m, err := loadModule(t.Context(), s, []string{"main.tf"})
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"var.required":        "explicit null uses the default",
		"var.maybe":           "explicit null overrides the default",
		"var.cfg.enabled":     "missing or null uses the default",
		"var.cfg.description": "optional, nullable, missing becomes null",
		"var.cfg.nested.n":    "missing or null uses the default",
	} {
		p := params{Position: d.pos(strings.LastIndex(source, path) + len(path))}
		result, code := m.request("textDocument/hover", "", "main.tf", nil, p)
		if code != 0 {
			t.Fatal(path)
		}
		value := result.(object)["contents"].(object)["value"].(string)
		if !strings.Contains(value, want) || strings.Contains(value, "private-example") {
			t.Fatal(value)
		}
		choices := m.completion(m.files["main.tf"], strings.LastIndex(source, path)+len(path)).([]object)
		if len(choices) != 1 || !strings.Contains(choices[0]["detail"].(string), want) {
			t.Fatal(path, choices)
		}
	}
}

func TestNullableFlagConversions(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"false", "uses"}, {`"false"`, "uses"}, {`"0"`, "uses"},
		{"true", "overrides"}, {`"true"`, "overrides"}, {`"1"`, "overrides"},
	} {
		source := "variable \"opt\" {\n type = number\n default = 42\n nullable = " + tc.raw + "\n}"
		snap := newSnapshot().With(map[string]any{"main.tf": newDocument(source)})
		m, err := loadModule(t.Context(), snap, []string{"main.tf"})
		if err != nil {
			t.Fatal(err)
		}
		if detail := m.metadata("var.opt"); !strings.Contains(detail, "explicit null "+tc.want+" the default") {
			t.Errorf("nullable = %s: %s", tc.raw, detail)
		}
	}
}

func navigateDocs(t *testing.T, docs map[string]*document, root, name, method string, p params) (any, int) {
	t.Helper()
	view := &project{ctx: t.Context(), folders: []string{root}, open: map[string]map[string]*document{root: docs}, uris: map[string]string{}, modules: map[string]*module{}}
	return view.navigate("textDocument/"+method, root, name, p)
}
