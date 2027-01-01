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

	"github.com/hashicorp/hcl/v2/hclsyntax"
)

func TestDiagnosticAnchors(t *testing.T) {
	root, _ := workspaceFixture(t, map[string]string{"values.tfvars": `x = "😀"`, "a.tf": "x = 1", "closed.tf": "y = 1", "b.tf": "y = 1"})
	if err := os.Symlink("values.tfvars", filepath.Join(root, "alias.tfvars")); err != nil {
		t.Fatal(err)
	}
	if inputDocument(root, "alias.tfvars") != nil {
		t.Fatal("symlinked input can be linked")
	}
	if CanLinkInput(root, "values.tfvars", []string{filepath.Join(root, "other.tfvars")}, false) {
		t.Fatal("different explicit input made the diagnostic linkable")
	}
	if !CanLinkInput(root, "values.tfvars", []string{"values.tfvars", "other.tfvars"}, false) {
		t.Fatal("unrelated explicit input blocked a local link")
	}
	open := func(name string) buffer { return buffer{fileURI(filepath.Join(root, name)), 2} }
	at := func(name string) Location { return Location{name, 1, 1, 1, 2} }
	for _, tc := range []struct {
		name, primary, target string
		related               []Location
		call                  Location
		linkInput             bool
		links                 []string
	}{
		{"no anchor", "closed.tf", "", []Location{at("other.tf")}, Location{}, false, nil},
		{"open related only", "closed.tf", "b.tf", []Location{at("other.tf"), at("b.tf"), at("a.tf")}, Location{}, false, []string{"other.tf", "a.tf"}},
		{"load input", "values.tfvars", "a.tf", []Location{at("a.tf")}, Location{}, true, []string{"values.tfvars"}},
		{"do not read incidental input", "values.tfvars", "a.tf", []Location{at("a.tf")}, Location{}, false, nil},
		{"closed non-input", "other.tfvars", "b.tf", []Location{at("other.tfvars"), at("b.tf"), at("other.tfvars"), at("a.tf")}, Location{}, false, []string{"a.tf"}},
		{"missing call range", "../outside/main.tf", "", nil, at("missing.tf"), false, nil},
		{"call fallback", "../outside/main.tf", "a.tf", nil, at("a.tf"), false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := workspace{rootDir: root, folders: []string{root}, open: map[string]buffer{"a.tf": open("a.tf"), "b.tf": open("b.tf"), "other.tfvars": open("other.tfvars")}, docs: map[string]*document{}}
			for _, name := range []string{"a.tf", "b.tf", "other.tf", "other.tfvars"} {
				w.docs[name] = newDocument("q = 1")
			}
			di := Diagnostic{File: tc.primary, Line: 1, Column: 1, EndLine: 1, EndColumn: 2, Related: tc.related, ModuleCall: tc.call, LinkInput: tc.linkInput, ID: "finding", ModuleSource: []byte("s = 2")}
			got, item := w.render(root, di, true)
			if got != tc.target {
				t.Fatalf("target %q, want %q: %v", got, tc.target, item)
			}
			if got == "" {
				return
			}
			if item["data"].(object)["relocated"] != true {
				t.Errorf("missing relocation: %v", item)
			}
			var links []string
			for _, link := range asObjects(item["relatedInformation"]) {
				links = append(links, filepath.Base(localURIPath(link["location"].(object)["uri"].(string))))
			}
			if !reflect.DeepEqual(links, tc.links) {
				t.Errorf("links %v, want %v", links, tc.links)
			}
		})
	}
}

func asObjects(v any) []object { items, _ := v.([]object); return items }

func TestLinkedDiagnosticVersions(t *testing.T) {
	base := t.TempDir()
	root, child := filepath.Join(base, "root"), filepath.Join(base, "child")
	for _, dir := range []string{root, child} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	all := projects{}
	put := func(dir, name, text string, version int) string {
		w := all.get(dir)
		uri := "file://localhost" + strings.TrimPrefix(fileURI(filepath.Join(dir, name)), "file://")
		w.open[name], w.docs[name] = buffer{uri, version}, newDocument(text)
		return uri
	}
	rootURI := put(root, "a.tf", "root", 1)
	childURI := put(child, "a.tf", "😀child", 4)
	put(child, "a.tfvars", "not inherited", 5)
	w := all.overlay(root)
	w.folders = []string{base}
	name := "../child/a.tf"
	di := Diagnostic{File: name, Line: 1, Column: 2, EndLine: 1, EndColumn: 3, Message: "child failure", ModuleCall: Location{"a.tf", 1, 1, 1, 2}, ModuleSource: []byte("disk")}
	if len(w.docs) != 2 {
		t.Fatalf("incorrect overlay: %v", w.docs)
	}
	sets := w.diagnosticSets(t.Context(), root, []Diagnostic{di}, true)
	set := sets[childURI]
	if sets[rootURI].version == nil || *sets[rootURI].version != 1 || len(sets[rootURI].items) != 0 || set.version == nil || *set.version != 4 || len(set.items) != 1 || set.items[0]["range"] != (span{position{0, 2}, position{0, 3}}) {
		t.Fatalf("wrong uri, version or overlay range: %v", sets)
	}
	closed := all.overlay(root)
	closed.folders = []string{base}
	delete(closed.docs, name)
	delete(closed.linked, name)
	closedSets := closed.diagnosticSets(t.Context(), root, []Diagnostic{di, {File: "a.tf", Message: "root failure"}}, true)
	closedURI := fileURI(filepath.Join(child, "a.tf"))
	if got := closedSets[closedURI]; got.version != nil || len(got.items) != 1 || len(closedSets[rootURI].items) != 1 {
		t.Fatalf("closed external diagnostic: %v", closedSets)
	}
	w.folders, w.external = []string{root}, nil
	if _, ok := w.diagnosticBuffer(name); ok {
		t.Fatal("outside buffer can guard a fix")
	}
	if _, ok := w.diagnosticBuffer("unknown.tf"); ok {
		t.Fatal("missing buffer can guard a fix")
	}
	sets = w.diagnosticSets(t.Context(), root, []Diagnostic{di}, true)
	if len(sets) != 1 || len(sets[rootURI].items) != 1 || sets[rootURI].items[0]["data"].(object)["relocated"] != true {
		t.Fatalf("outside diagnostic: %v", sets)
	}
}

func TestScheduledDiagnosticScope(t *testing.T) {
	base := t.TempDir()
	root, other := filepath.Join(base, "root"), filepath.Join(base, "other")
	for _, dir := range []string{root, other} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	s := &server{ctx: t.Context(), stream: &stream{w: &out, publications: map[string]diagnosticPublication{}}, folders: map[string]bool{}, workspaces: projects{}}
	s.session(message{Method: "initialize", ID: json.RawMessage(`1`), Params: must(json.Marshal(object{"workspaceFolders": []object{{"uri": fileURI(base)}}}))})
	var p params
	p.TextDocument.URI = fileURI(filepath.Join(root, "main.tf"))
	p.TextDocument.Text = "x = 1"
	s.analyze = func(context.Context, string, map[string][]byte) []Diagnostic {
		return []Diagnostic{{File: "../other/main.tf", ModuleCall: Location{"main.tf", 1, 1, 1, 2}, ModuleSource: []byte("x = 2"), Message: "child"}}
	}
	s.documentChanged("textDocument/didOpen", filepath.Join(root, "main.tf"), p)
	s.work.Wait()
	if got := s.combined(fileURI(filepath.Join(other, "main.tf"))); len(got.items) != 1 || got.items[0]["message"] != "child" {
		t.Fatalf("workspace folder omitted: %v", got)
	}
	w := s.workspaces[root]
	passes := 0
	s.validate = func(context.Context, string, map[string][]byte) []Diagnostic { passes++; return nil }
	s.analyze = func(context.Context, string, map[string][]byte) []Diagnostic { w.cancel(); return nil }
	s.schedule(w, root, false)
	s.work.Wait()
	if passes != 0 {
		t.Fatal("superseded revision started provider validation")
	}
}

func TestPublishClosedRevision(t *testing.T) {
	var out bytes.Buffer
	s := &stream{w: &out, publications: map[string]diagnosticPublication{}}
	a, b := object{"message": "static"}, object{"message": "live"}
	v := 3
	set := func(items ...object) map[string]diagnosticSet {
		return map[string]diagnosticSet{"uri": {version: &v, items: items}}
	}
	s.publish(t.Context(), "a", set(a), false)
	s.publish(t.Context(), "b", set(b), true)
	if got := s.combined("uri").items; !reflect.DeepEqual(got, []object{a, b}) {
		t.Fatalf("same version lost findings: %v", got)
	}
	s.closeDiagnostics("a", "uri", false)
	if got := s.combined("uri"); got.version != nil || len(got.items) != 0 {
		t.Fatalf("closed URI can republish: %v", got)
	}
	out.Reset()
	s.publish(t.Context(), "a", set(a), false)
	if out.Len() == 0 {
		t.Fatal("reopened buffer suppressed after close")
	}
	out.Reset()
	ctx, stop := context.WithCancel(t.Context())
	stop()
	s.sendContext(ctx, object{"method": "canceled"})
	if out.Len() != 0 {
		t.Fatal("canceled notification was sent")
	}
	s.err = io.ErrClosedPipe
	s.publish(t.Context(), "a", set(b), true)
	if got := s.combined("uri").items; !reflect.DeepEqual(got, []object{a}) {
		t.Fatalf("publication committed after writer error: %v", got)
	}
}

func FuzzQuickFix(f *testing.F) {
	f.Add("replacement", uint8(7), "{}")
	f.Add("bad value", uint8(2), "[]")
	f.Add("inpt", uint8(1), "null")
	f.Fuzz(func(t *testing.T, suggestion string, revision uint8, payload string) {
		if len(suggestion)+len(payload) > 1024 {
			return
		}
		const name = "main.tf"
		const source = "variable \"input\" {}\noutput \"x\" { value = var.inpt }\n"
		doc := newDocument(source)
		b := buffer{"file:///workspace/main.tf", int(revision)}
		start := strings.Index(source, "inpt")
		r := doc.extent(start, start+len("inpt"))
		var p params
		p.TextDocument.URI = b.uri
		p.Context.Diagnostics = []json.RawMessage{json.RawMessage(payload)}
		if got := codeActions(t.Context(), name, doc, b, false, p); len(got) != 0 {
			t.Fatal("accepted a diagnostic not issued for this buffer")
		}
		const code = "TFCK_REFERENCE"
		data := object{"suggestion": suggestion, "editGuard": editGuard(doc, b, r, code, suggestion)}
		p.Context.Diagnostics = []json.RawMessage{must(json.Marshal(object{"source": "tfck", "code": code, "range": r, "data": data}))}
		actions := codeActions(t.Context(), name, doc, b, false, p)
		if suggestion == "inpt" || !hclsyntax.ValidIdentifier(suggestion) || !utf8.ValidString(suggestion) {
			if len(actions) != 0 {
				t.Fatal("offered a no-op or invalid identifier")
			}
			return
		}
		if len(actions) != 1 {
			t.Fatalf("authenticated diagnostic produced %d actions", len(actions))
		}
		edits := actions[0]["edit"].(object)["changes"].(object)[b.uri].([]object)
		if len(edits) != 1 || edits[0]["range"] != r || edits[0]["newText"] != suggestion {
			t.Fatalf("incorrect replacement: %v", edits)
		}
		b.version++
		if got := codeActions(t.Context(), name, doc, b, false, p); len(got) != 0 {
			t.Fatal("accepted a stale diagnostic")
		}
	})
}

func TestFrameLimit(t *testing.T) {
	const limit = 32 << 20
	for _, tc := range []struct {
		length int
		err    error
	}{{limit, io.EOF}, {limit + 1, invalid}} {
		_, err := readFrame(bufio.NewReader(strings.NewReader(fmt.Sprintf("Content-Length: %d\r\n\r\n", tc.length))))
		if err != tc.err {
			t.Errorf("length %d: %v, want %v", tc.length, err, tc.err)
		}
	}
}

func TestRequestContextRetired(t *testing.T) {
	var out bytes.Buffer
	s := &server{stream: &stream{w: &out}, active: map[string]context.CancelFunc{}}
	id := json.RawMessage(`1`)
	for range 2 {
		ctx, stop := context.WithCancel(t.Context())
		s.respond(id, ctx, stop, func() (any, int) { return "answer", 0 })
		s.work.Wait()
		if ctx.Err() == nil {
			stop()
			t.Fatal("finished request kept its context")
		}
		frame, err := readFrame(bufio.NewReader(&out))
		if err != nil || !strings.Contains(string(frame), `"result":"answer"`) {
			t.Fatalf("request ID not reusable: %s, %v", frame, err)
		}
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	s.respond(id, ctx, stop, func() (any, int) { <-ctx.Done(); return nil, 0 })
	dup, cancelDup := context.WithCancel(t.Context())
	defer cancelDup()
	s.respond(id, dup, cancelDup, func() (any, int) { return "duplicate", 0 })
	if dup.Err() == nil {
		t.Error("duplicate kept its context")
	}
	s.session(message{Method: "$/cancelRequest", Params: json.RawMessage(`{"id":1}`)})
	s.work.Wait()
	r := bufio.NewReader(&out)
	for _, want := range []int{-32600, -32800} {
		frame, err := readFrame(r)
		if err != nil || !strings.Contains(string(frame), fmt.Sprint(want)) {
			t.Fatalf("wanted %d: %s, %v", want, frame, err)
		}
	}
}
