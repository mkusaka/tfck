package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// client talks to a running server. Published diagnostics are kept by URI, as
// "version:message,message".
type client struct {
	t         *testing.T
	in        *io.PipeWriter
	out       frameSink
	published map[string]string
	id        int
}

func (c *client) write(body string) {
	c.t.Helper()
	if _, err := fmt.Fprintf(c.in, "Content-Length: %d\r\n\r\n%s", len(body), body); err != nil {
		c.t.Fatal(err)
	}
}

func (c *client) send(id any, method string, p any) {
	c.t.Helper()
	msg := object{"method": method, "params": p}
	if id != nil {
		msg["id"] = id
	}
	b, err := json.Marshal(msg)
	if err != nil {
		c.t.Fatal(err)
	}
	c.write(string(b))
}

func (c *client) notify(method string, p any) { c.t.Helper(); c.send(nil, method, p) }

// next returns the next message that is not a publication.
func (c *client) next(done func() bool) object {
	c.t.Helper()
	for !done() {
		select {
		case frame := <-c.out:
			_, body, _ := strings.Cut(frame, "\r\n\r\n")
			var msg object
			if err := json.Unmarshal([]byte(body), &msg); err != nil || msg["jsonrpc"] != "2.0" {
				c.t.Fatal("invalid message", body)
			}
			if msg["method"] != "textDocument/publishDiagnostics" {
				return msg
			}
			p := msg["params"].(object)
			var messages []string
			for _, d := range p["diagnostics"].([]any) {
				messages = append(messages, d.(object)["message"].(string))
			}
			c.published[p["uri"].(string)] = fmt.Sprint(p["version"], ":", strings.Join(messages, ","))
		case <-time.After(5 * time.Second):
			c.t.Fatal("no message", c.published)
		}
	}
	return nil
}

// reply waits for a response and gives its result, or else its error code, as JSON.
func (c *client) reply(id any) string {
	c.t.Helper()
	msg := c.next(func() bool { return false })
	if want, _ := json.Marshal(id); fmt.Sprint(msg["id"]) != strings.Trim(string(want), `"`) && !(id == nil && msg["id"] == nil) {
		c.t.Fatal("response to another request", msg)
	}
	v := msg["result"]
	if e, ok := msg["error"].(object); ok {
		v = e["code"]
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func (c *client) call(method string, p any) string {
	c.t.Helper()
	c.id++
	c.send(c.id, method, p)
	return c.reply(c.id)
}

func (c *client) await(uri, want string) {
	c.t.Helper()
	c.next(func() bool { return c.published[uri] == want })
}

func TestSession(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	save := func(dir, name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	save(other, "o.tf", "locals { elsewhere = 1 }\n")
	save(root, "sib.tf", "variable \"sib\" {}\n")
	uri := fileURI(filepath.Join(root, "main.tf"))
	const source = "locals {\n  x=upper(var.sib)\n}\nresource \"t\" \"r\" {\n  on = \n}\n"
	blocked, release := make(chan struct{}), make(chan struct{})
	arguments := func(_ string, files map[string][]byte, _ string, _, _ []string) []Argument {
		if strings.Contains(string(files["main.tf"]), "block") {
			blocked <- struct{}{}
			<-release
		}
		if files["sib.tf"] == nil {
			t.Error("no overlay", files)
		}
		return []Argument{{Name: "on", Type: "bool"}}
	}
	// The finding names the revision and the rules that it was made with.
	analyze := func(_ context.Context, dir string, files map[string][]byte) []Diagnostic {
		rules, _ := os.ReadFile(filepath.Join(dir, ".tfck.hcl"))
		first, _, _ := strings.Cut(string(files["main.tf"]), "\n")
		return []Diagnostic{{File: "main.tf", Message: first + string(rules), Line: 1, Column: 1, EndLine: 1, EndColumn: 2}}
	}
	r, w := io.Pipe()
	c := &client{t: t, in: w, out: make(frameSink, 256), published: map[string]string{}}
	done := make(chan error, 1)
	go func() { done <- ServeWithProviders(t.Context(), r, c.out, analyze, nil, arguments) }()
	t.Cleanup(func() { w.Close() })

	result := c.call("initialize", object{"rootUri": fileURI(other), "workspaceFolders": []object{{"uri": fileURI(root)}}, "capabilities": object{
		"textDocument": object{"publishDiagnostics": object{"relatedInformation": true}},
		"workspace":    object{"didChangeWatchedFiles": object{"dynamicRegistration": true}}}})
	want, _ := json.Marshal(capabilities())
	var a, b any
	if json.Unmarshal(want, &a) != nil || json.Unmarshal([]byte(result), &b) != nil || fmt.Sprint(a) != fmt.Sprint(b) {
		t.Fatal(result)
	}
	for _, glob := range patterns {
		if !strings.Contains(result, glob) && (glob != "**/.tfck.hcl") {
			t.Error("no file operation for", glob, result)
		}
	}
	c.notify("initialized", object{})
	registration, _ := json.Marshal(c.next(func() bool { return false }))
	if !strings.Contains(string(registration), "client/registerCapability") || strings.Count(string(registration), "globPattern") != len(patterns) {
		t.Fatal(string(registration))
	}
	c.write(`{"jsonrpc":"2.0","id":"tfck-register","result":null}`)
	document := object{"uri": uri}
	c.notify("textDocument/didOpen", object{"textDocument": object{"uri": uri, "version": 1, "text": source}})
	c.await(uri, "1:locals {")

	at := func(line, character int) object {
		return object{"textDocument": document, "position": position{line, character}}
	}
	expect := func(method string, p object, parts ...string) {
		t.Helper()
		got := c.call(method, p)
		for _, part := range parts {
			if !strings.Contains(got, part) {
				t.Errorf("%s lacks %s: %s", method, part, got)
			}
		}
	}
	expect("textDocument/documentSymbol", object{"textDocument": document}, `"name":"local.x"`, `"name":"t.r"`)
	expect("textDocument/hover", at(1, 14), "var.sib : dynamic")
	expect("textDocument/definition", at(1, 16), "sib.tf")
	expect("textDocument/documentHighlight", at(1, 16), `"character":14`)
	expect("textDocument/documentLink", object{"textDocument": document}, "[]")
	expect("textDocument/signatureHelp", at(1, 10), "upper(")
	expect("textDocument/formatting", object{"textDocument": document}, "null") // The text does not parse.
	expect("textDocument/codeAction", object{"textDocument": document, "context": object{}}, "[]")
	// Values of the argument come first, then names of the module.
	expect("textDocument/completion", at(4, 7), `"label":"true"`, `"label":"false"`, `"label":"upper"`)
	expect("workspace/symbol", object{"query": "sib"}, "var.sib")
	expect("workspace/willRenameFiles", object{"files": []object{{"oldUri": fileURI(root), "newUri": fileURI(root + "x")}}}, "null")

	for _, tc := range []struct {
		method string
		params any
		want   string
	}{
		{"textDocument/hover", object{"textDocument": object{"uri": fileURI(filepath.Join(root, "sib.tf.json"))}}, "-32602"},
		{"textDocument/hover", object{"textDocument": object{"uri": fileURI(filepath.Join(other, "o.tf"))}}, "-32602"},
		{"textDocument/hover", object{"textDocument": object{"uri": "untitled:x"}}, "-32601"},
		{"textDocument/hover", "text", "-32602"},
		{"textDocument/unknown", object{"textDocument": document}, "-32601"},
		{"textDocument/hover", at(99, 0), "-32602"},
	} {
		if got := c.call(tc.method, tc.params); got != tc.want {
			t.Error(tc.method, tc.params, got)
		}
	}
	c.notify("textDocument/hover", "text")
	c.notify("textDocument/hover", object{"textDocument": object{"uri": "untitled:x"}})
	c.notify("textDocument/willSave", object{"textDocument": document})
	c.notify("textDocument/didSave", object{"textDocument": object{"uri": fileURI(filepath.Join(other, "o.tf"))}})
	c.notify("textDocument/didChange", object{"textDocument": object{"uri": fileURI(filepath.Join(other, "o.tf")), "version": 5}})
	c.notify("textDocument/didClose", object{"textDocument": object{"uri": fileURI(filepath.Join(other, "o.tf"))}})
	c.notify("$/cancelRequest", object{"id": 999})
	c.write("{")
	if got := c.reply(nil); got != "-32700" {
		t.Error("invalid JSON", got)
	}

	// A request in flight keeps its identifier until it is canceled.
	edit := func(version int, changes ...change) {
		c.notify("textDocument/didChange", object{"textDocument": object{"uri": uri, "version": version}, "contentChanges": changes})
	}
	edit(2, change{Text: "# block\nresource \"t\" \"r\" {\n  \n}\n"})
	c.await(uri, "2:# block")
	c.send("slow", "textDocument/completion", at(2, 2))
	<-blocked
	c.send("slow", "textDocument/completion", at(2, 2))
	if got := c.reply("slow"); got != "-32600" {
		t.Error("duplicate", got)
	}
	c.notify("$/cancelRequest", object{"id": "slow"})
	c.call("textDocument/documentSymbol", object{"textDocument": document}) // The cancellation has been read.
	release <- struct{}{}
	if got := c.reply("slow"); got != "-32800" {
		t.Error("canceled", got)
	}

	// An old version and a range outside the text change nothing.
	edit(1, change{Text: "# old"})
	edit(3, change{Range: &span{position{9, 0}, position{9, 0}}, Text: "x"})
	edit(3, change{Text: "# three\nlocals { y = local.late }\n"})
	c.await(uri, "3:# three")

	save(root, "late.tf", "locals { late = 1 }\n")
	c.notify("textDocument/didSave", object{"textDocument": document})
	expect("textDocument/definition", at(1, 20), "late.tf")
	save(root, "later.tf", "locals { later = 1 }\n")
	c.notify("workspace/didChangeWatchedFiles", object{"changes": []object{{"uri": fileURI(filepath.Join(root, "later.tf"))}}})
	expect("workspace/symbol", object{"query": "later"}, "local.later")
	save(root, ".tfck.hcl", "!")
	c.notify("workspace/didChangeWatchedFiles", object{"changes": []object{{"uri": fileURI(filepath.Join(root, ".tfck.hcl"))}}})
	c.await(uri, "3:# three!")

	// Folders decide what a search covers.
	save(root, ".tfck.hcl", "?")
	c.notify("workspace/didChangeWorkspaceFolders", object{"event": object{"added": []object{{"uri": fileURI(other)}}}})
	c.await(uri, "3:# three?")
	expect("workspace/symbol", object{"query": "elsewhere"}, "local.elsewhere")
	c.notify("workspace/didChangeWorkspaceFolders", object{"event": object{"removed": []object{{"uri": fileURI(other)}}}})
	expect("workspace/symbol", object{"query": "elsewhere"}, "[]")
	c.notify("workspace/didChangeWorkspaceFolders", "text")

	lock := fileURI(filepath.Join(root, ".terraform.lock.hcl"))
	c.notify("textDocument/didOpen", object{"textDocument": object{"uri": lock, "version": 1, "text": ""}})
	expect("textDocument/documentSymbol", object{"textDocument": object{"uri": lock}}, "null")
	c.notify("textDocument/didClose", object{"textDocument": object{"uri": lock}})
	c.notify("textDocument/didClose", object{"textDocument": document})
	c.await(uri, "<nil>:")
	expect("textDocument/hover", at(0, 0), "-32602")

	if got := c.call("shutdown", nil); got != "null" {
		t.Error("shutdown", got)
	}
	c.notify("textDocument/didOpen", object{"textDocument": object{"uri": uri, "version": 1, "text": ""}})
	if got := c.call("textDocument/hover", at(0, 0)); got != "-32600" {
		t.Error("after shutdown", got)
	}
	c.notify("exit", nil)
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no exit")
	}
	if len(c.out) != 0 {
		t.Error("unexpected output", <-c.out)
	}
}

// Without the capability nothing is registered, and rootUri names the folder.
func TestSessionDefaults(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.tf"), []byte("locals { rooted = 1 }"), 0600); err != nil {
		t.Fatal(err)
	}
	r, w := io.Pipe()
	c := &client{t: t, in: w, out: make(frameSink, 16), published: map[string]string{}}
	done := make(chan error, 1)
	go func() { done <- ServeContext(t.Context(), r, c.out, nil) }()
	c.call("initialize", object{"rootUri": fileURI(root)})
	c.notify("initialized", object{})
	if got := c.call("workspace/symbol", object{}); !strings.Contains(got, "local.rooted") {
		t.Error(got)
	}
	w.Close()
	if err := <-done; err != nil || len(c.out) != 0 {
		t.Error(err, len(c.out))
	}
}

func TestFrames(t *testing.T) {
	for _, tc := range []struct {
		input, want string
		ok          bool
	}{
		{"Content-Length: 2\r\n\r\n{}", "{}", true},
		{"content-length:0\r\nType: x\r\n\r\n", "", true},
		{"\r\n{}", "", false},
		{"Content-Length: -2\r\n\r\n{}", "", false},
		{"Content-Length: 33554433\r\n\r\n", "", false},
		{"Content-Length: x\r\n\r\n", "", false},
		{"Content-Length: 2\r\nContent-Length: 2\r\n\r\n{}", "", false},
		{"Content-Length: 3\r\n\r\n{}", "", false},
		{strings.Repeat("A: b\r\n", 32) + "Content-Length: 2\r\n\r\n{}", "", false},
		{strings.Repeat("A", 5000), "", false},
	} {
		got, err := readFrame(bufio.NewReader(strings.NewReader(tc.input)))
		if (err == nil) != tc.ok || tc.ok && string(got) != tc.want {
			t.Errorf("%.40q: %q %v", tc.input, got, err)
		}
	}
}

func TestLocalURIs(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "a b#?.tf")
	uri := fileURI(path)
	if localURIPath(uri) != path || localURIPath(strings.Replace(uri, "file://", "file://localhost", 1)) != path || filePath(uri) != path {
		t.Error("round trip", uri)
	}
	plain := fileURI(filepath.Join(root, "a.tf"))
	for _, bad := range []string{"%", "https" + strings.TrimPrefix(plain, "file"), strings.Replace(plain, "file://", "file://remote", 1), plain + "?q=1", plain + "#f", "file:a.tf", plain + "%00"} {
		if got := localURIPath(bad); got != "" {
			t.Error(bad, got)
		}
	}
	for name, want := range map[string]bool{"a.tf": true, "a.tf.json": true, "a.tfvars": true, ".terraform.lock.hcl": true, "a.hcl": false, "a.txt": false} {
		if got := filePath(fileURI(filepath.Join(root, name))) != ""; got != want {
			t.Error(name, got)
		}
	}
}

// A publication replaces all findings of a URI, so those of several modules
// are merged, but never across versions.
func TestPublications(t *testing.T) {
	var out strings.Builder
	s := &stream{w: &out, publications: map[string]diagnosticPublication{}}
	one, two := 1, 2
	x, y := object{"n": "x"}, object{"n": "y"}
	sets := func(version *int, uri string, items ...object) map[string]diagnosticSet {
		return map[string]diagnosticSet{uri: {version, items}}
	}
	written := func() string {
		var got []string
		r := bufio.NewReader(strings.NewReader(out.String()))
		for {
			frame, err := readFrame(r)
			if err != nil {
				break
			}
			var msg struct {
				Params struct {
					URI         string
					Version     *int
					Diagnostics []struct{ N string }
				}
			}
			if json.Unmarshal(frame, &msg) != nil {
				t.Fatal(string(frame))
			}
			line := msg.Params.URI
			if msg.Params.Version != nil {
				line += fmt.Sprint(" v", *msg.Params.Version)
			}
			for _, d := range msg.Params.Diagnostics {
				line += " " + d.N
			}
			got = append(got, line)
		}
		out.Reset()
		return strings.Join(got, "; ")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for i, tc := range []struct {
		do   func()
		want string
	}{
		{func() { s.publish(t.Context(), "a", sets(&one, "u", x), false) }, "u v1 x"},
		{func() { s.publish(t.Context(), "b", sets(nil, "u", y), false) }, ""},
		{func() { s.publish(t.Context(), "b", sets(&one, "u", x, y), true) }, "u v1 x y"},
		{func() { s.publish(t.Context(), "b", sets(&one, "u", x), false) }, "u v1 x"},
		{func() { s.publish(t.Context(), "b", sets(&two, "u", y), false) }, "u v2 y"},
		{func() { s.publish(t.Context(), "b", sets(&two, "u", x), true) }, "u v2 x"},
		{func() { s.publish(t.Context(), "b", sets(&two, "u", y), false) }, ""}, // Unchanged static findings.
		{func() { s.publish(canceled, "b", sets(&two, "u"), true) }, ""},
		{func() { s.publish(t.Context(), "b", sets(&two, "w", y), true) }, "u v1 x; w v2 y"},
		{func() { s.publish(t.Context(), "a", sets(nil, "w", x), true) }, "u"},
		{func() { s.closeDiagnostics("b", "u", true) }, "w x; u"},
		{func() { s.publish(t.Context(), "c", sets(&one, "z", y), false) }, "z v1 y"},
		{func() { s.closeDiagnostics("c", "z", false) }, "z"},
		{func() { s.publish(t.Context(), "c", sets(&one, "v", y), true) }, "v v1 y"},
	} {
		tc.do()
		if got := written(); got != tc.want {
			t.Errorf("step %d: %q, want %q", i, got, tc.want)
		}
	}
	if len(s.publications["c"].static) != 0 {
		t.Error("closed findings are kept")
	}
	s.err = io.ErrClosedPipe
	s.publish(t.Context(), "a", sets(&two, "u", x), true)
	s.send(object{})
	s.writeDiagnostics("u", diagnosticSet{})
	if out.Len() != 0 {
		t.Error("wrote after a failure", out.String())
	}
	s = &stream{w: failingWriter{}}
	s.send(object{})
	if s.err == nil {
		t.Error("lost a write error")
	}
	s = &stream{w: &out}
	s.send(object{"f": func() {}})
	if s.err == nil || out.Len() != 0 {
		t.Error("lost an encoding error")
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

// Watch events only mark directories. File operations also move or drop
// buffers, all old names before any new one.
func TestFileOperations(t *testing.T) {
	left, right := t.TempDir(), t.TempDir()
	uri := func(dir, name string) string { return fileURI(filepath.Join(dir, name)) }
	s := &stream{w: io.Discard, publications: map[string]diagnosticPublication{}}
	all := projects{}
	canceled := 0
	open := func(dir, name string) {
		w := all.get(dir)
		w.docs[name], w.open[name] = newDocument(name), buffer{uri(dir, name), 1}
		w.cancel = func() { canceled++ }
	}
	state := func() string {
		var got []string
		for dir, w := range all {
			for name, b := range w.open {
				if b.uri != uri(dir, name) {
					t.Error("URI", b.uri)
				}
				side := "left"
				if dir == right {
					side = "right"
				}
				got = append(got, side+"/"+name+"="+w.docs[name].text)
			}
			if len(w.docs) != len(w.open) {
				t.Error("documents", w.docs)
			}
		}
		slices.Sort(got)
		return strings.Join(got, " ")
	}
	marks := func(dirs map[string]bool) string {
		var got []string
		for dir, config := range dirs {
			side := map[string]string{left: "left", right: "right"}[dir]
			got = append(got, fmt.Sprint(side, "=", config))
		}
		slices.Sort(got)
		return strings.Join(got, " ")
	}
	rename := func(pairs ...string) string {
		var p params
		for i := 0; i < len(pairs); i += 2 {
			p.Files = append(p.Files, fileChange{OldURI: pairs[i], NewURI: pairs[i+1]})
		}
		return marks(all.fileChanges(s, "workspace/didRenameFiles", p))
	}
	check := func(got, want, files string) {
		t.Helper()
		if got != want || state() != files {
			t.Errorf("marked %q, open %q; want %q, %q", got, state(), want, files)
		}
	}
	open(left, "a.tf")
	open(left, "b.tf")
	check(rename(uri(left, "a.tf"), uri(left, "b.tf"), uri(left, "b.tf"), uri(left, "a.tf")), "left=true", "left/a.tf=b.tf left/b.tf=a.tf")
	check(rename(uri(left, "a.tf"), uri(left, "a.tf")), "left=true", "left/a.tf=b.tf left/b.tf=a.tf")
	check(rename("untitled:x", uri(left, "c.tf")), "left=true", "left/a.tf=b.tf left/b.tf=a.tf")
	check(rename(uri(left, "a.tf"), uri(right, "v.tfvars")), "left=true right=false", "left/b.tf=a.tf right/v.tfvars=b.tf")
	// The destination keeps its own buffer.
	check(rename(uri(left, "b.tf"), uri(right, "v.tfvars")), "left=true right=false", "right/v.tfvars=b.tf")
	if all[left] != nil || canceled == 0 {
		t.Error("the empty module stays", canceled)
	}
	check(rename(uri(right, "v.tfvars"), uri(right, "v.txt")), "right=false", "")
	if got := rename(uri(left, "d"), fileURI(right)); got != "right=true" {
		t.Error("directory", got)
	}

	open(left, "a.tf")
	open(left, "b.tf")
	change := func(method, target string) string {
		var p params
		p.Files = []fileChange{{URI: target}}
		p.Changes = []struct{ URI string }{{uri(right, "w.tf")}, {"untitled:x"}}
		return marks(all.fileChanges(s, method, p))
	}
	check(change("workspace/didDeleteFiles", uri(left, "a.tf")), "left=true right=true", "left/b.tf=b.tf")
	check(change("workspace/didCreateFiles", uri(left, "n.tfvars")), "left=false right=true", "left/b.tf=b.tf")
	check(change("workspace/didChangeWatchedFiles", uri(left, "a.tf")), "right=true", "left/b.tf=b.tf")

	// Configuration can be a module of any other, inputs only matter where they are.
	all.get(right)
	if got := all.affected(map[string]bool{left: false, "gone": false}); len(got) != 1 || got[left] != all[left] {
		t.Error("affected", got)
	}
	if got := all.affected(map[string]bool{left: true}); len(got) != 2 {
		t.Error("affected", got)
	}
}

func TestRulesChanges(t *testing.T) {
	rules := fileURI(filepath.Join(t.TempDir(), ".tfck.hcl"))
	for _, p := range []params{
		{Changes: []struct{ URI string }{{rules}}},
		{Files: []fileChange{{URI: rules}}},
		{Files: []fileChange{{OldURI: rules}}},
		{Files: []fileChange{{NewURI: rules}}},
	} {
		if !p.changesRules() {
			t.Error("missed", p)
		}
	}
	if (params{Files: []fileChange{{URI: "file:///a.tf"}}}).changesRules() {
		t.Error("no rules file")
	}
}
