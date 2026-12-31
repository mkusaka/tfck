package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/provider"
)

func TestDynamicProviderArgumentQuickFix(t *testing.T) {
	const name = "main.tf"
	const source = `variable "rules" { type = list(string) }
resource "fixture_item" "test" {
  dynamic "rule" {
    for_each = var.rules
    content { nmae = rule.value }
  }
}`
	root := t.TempDir()
	path := filepath.Join(root, "schema.json")
	if err := os.WriteFile(path, []byte(`{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/fixture":{"resource_schemas":{"fixture_item":{"block":{"block_types":{"rule":{"nesting_mode":"list","block":{"attributes":{"name":{"type":"string","optional":true}}}}}}}}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	reg, err := provider.Load(path, "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := analysis.Analyze(t.Context(), analysis.Options{Root: root, Provider: reg, Files: map[string][]byte{name: []byte(source)}})
	if err != nil || len(r.Diagnostics) != 1 {
		t.Fatal(err, r.Diagnostics)
	}
	d := r.Diagnostics[0]
	uri := fileURI(filepath.Join(root, name))
	b := buffer{uri: uri, version: 1}
	doc := newDocument(source)
	w := workspace{open: map[string]buffer{name: b}, docs: map[string]*document{name: doc}}
	_, diag := w.render(root, Diagnostic{File: name, Code: d.Code, Suggestion: d.Suggestion,
		Line: d.Range.Line, Column: d.Range.Column, EndLine: d.Range.EndLine, EndColumn: d.Range.EndColumn}, false)
	raw, err := json.Marshal(diag)
	if err != nil {
		t.Fatal(err)
	}
	var p params
	p.TextDocument.URI = uri
	p.Context.Diagnostics = []json.RawMessage{raw}
	got := codeActions(t.Context(), name, doc, b, false, p)
	want := object{"changes": object{uri: []object{{"range": span{position{4, 14}, position{4, 18}}, "newText": "name"}}}}
	if d.Code != "TFCK-V001" || len(got) != 1 || !reflect.DeepEqual(got[0]["edit"], want) {
		t.Fatal(d, got)
	}
}

func TestIgnoreWarningQuickFix(t *testing.T) {
	const name = "main.tf"
	const source = "locals {\r\n  result = try(1)\r\n}\r\n"
	root := t.TempDir()
	opt := analysis.Options{Root: root, Files: map[string][]byte{name: []byte(source)}}
	r, err := analysis.Analyze(t.Context(), opt)
	if err != nil || len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "TFCK_TRY" {
		t.Fatal(r.Diagnostics, err)
	}
	d := r.Diagnostics[0]
	b := buffer{uri: fileURI(filepath.Join(root, name)), version: 1}
	doc := newDocument(source)
	w := workspace{open: map[string]buffer{name: b}, docs: map[string]*document{name: doc}}
	var p params
	p.TextDocument.URI = b.uri
	warn := Diagnostic{File: name, Code: d.Code, Severity: d.Severity,
		Line: d.Range.Line, Column: d.Range.Column, EndLine: d.Range.EndLine, EndColumn: d.Range.EndColumn}
	set := func(di Diagnostic) {
		t.Helper()
		_, item := w.render(root, di, false)
		raw, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		p.Context.Diagnostics = []json.RawMessage{raw}
	}
	set(warn)
	got := codeActions(t.Context(), name, doc, b, true, p)
	at := position{1, 0}
	text := "  # tfck:ignore TFCK_TRY\r\n"
	want := object{"documentChanges": []object{{"textDocument": object{"uri": b.uri, "version": b.version},
		"edits": []object{{"range": span{at, at}, "newText": text}}}}}
	if len(got) != 1 || !reflect.DeepEqual(got[0]["edit"], want) || got[0]["isPreferred"] == true {
		t.Fatal(got)
	}
	start := doc.lines[at.Line]
	opt.Files[name] = []byte(source[:start] + text + source[start:])
	r, err = analysis.Analyze(t.Context(), opt)
	if err != nil || len(r.Diagnostics) != 0 || len(r.Suppressed) != 1 {
		t.Fatal(r, err)
	}
	if actions := codeActions(t.Context(), name, newDocument(string(opt.Files[name])), b, true, p); len(actions) != 0 {
		t.Fatal("offered a stale action", actions)
	}
	warn.Severity = "error"
	set(warn)
	if actions := codeActions(t.Context(), name, doc, b, true, p); len(actions) != 0 {
		t.Fatal("offered to ignore an error", actions)
	}
}

func TestCodeActionProtocol(t *testing.T) {
	const traversal = `locals { x = local.item.nmae }`
	for _, tc := range []struct {
		name, text, subject string
		want                [2]int
		versioned           bool
		adjust              func(object, object, func(string, int, object))
	}{
		{name: "dot and UTF-16", text: `locals { x = ["😀", local.item.nmae] }`, subject: ".nmae", want: [2]int{31, 35}, versioned: true},
		{name: "whole traversal", text: traversal, subject: "local.item.nmae", want: [2]int{24, 28}},
		{name: "undeclared reference", text: `locals { x = var.nmae.id }`, subject: "var.nmae.id", want: [2]int{17, 21}},
		{name: "undeclared resource", text: `locals { x = sample_item.nmae.id }`, subject: "sample_item.nmae.id", want: [2]int{25, 29}},
		{name: "attribute name", text: `locals { nmae = 1 }`, subject: "nmae", want: [2]int{9, 13}},
		{name: "language block type", text: "variable \"x\" {\nvalidaton {}\n}", subject: "validaton", want: [2]int{0, 9}},
		{name: "bare object key", text: `locals { x = { nmae = 1 } }`, subject: "nmae", want: [2]int{15, 19}},
		{name: "quoted object key", text: `locals { x = { "nmae" = 1 } }`, subject: `"nmae"`, want: [2]int{16, 20}},
		{name: "string value", text: `locals { x = "nmae" }`, subject: "nmae"},
		{name: "expression", text: `locals { x = local.nmae + local.nmae }`, subject: "local.nmae + local.nmae"},
		{name: "partial identifier", text: traversal, subject: "nma"},
		{name: "json", text: `{"locals":{"x":"${local.item.nmae}"}}`, subject: ".nmae"},
		{name: "invalid suggestion", text: traversal, subject: ".nmae"},
		{name: "no suggestion", text: traversal, subject: ".nmae"},
		{name: "relocated", text: traversal, subject: ".nmae"},
		{name: "conflicting suggestions", text: traversal, subject: ".nmae"},
		{name: "different source", text: traversal, subject: ".nmae", adjust: func(_ object, diag object, _ func(string, int, object)) {
			diag["source"] = "other"
		}},
		{name: "filter", text: traversal, subject: ".nmae", adjust: func(p, _ object, _ func(string, int, object)) {
			p["context"].(object)["only"] = []string{"refactor", "quickfix.not-offered"}
		}},
		{name: "empty filter", text: traversal, subject: ".nmae", adjust: func(p, _ object, _ func(string, int, object)) {
			p["context"].(object)["only"] = []string{}
		}},
		{name: "no filter", text: traversal, subject: ".nmae", want: [2]int{24, 28}, adjust: func(p, _ object, _ func(string, int, object)) {
			delete(p["context"].(object), "only")
		}},
		{name: "stale version", text: traversal, subject: ".nmae", adjust: func(p, _ object, send func(string, int, object)) {
			send("textDocument/didChange", 0, object{"textDocument": object{"uri": p["textDocument"].(object)["uri"], "version": 2}, "contentChanges": []change{}})
		}},
		{name: "same version after reopen", text: traversal, subject: ".nmae", adjust: func(p, _ object, send func(string, int, object)) {
			send("textDocument/didClose", 0, object{"textDocument": p["textDocument"]})
			send("textDocument/didOpen", 0, object{"textDocument": object{"uri": p["textDocument"].(object)["uri"], "version": 1, "text": strings.ReplaceAll(traversal, "nmae", "typo")}})
		}},
		{name: "range no longer matches", text: `locals { x = [local.nmae, local.typo] }`, subject: ".nmae", adjust: func(_ object, diag object, _ func(string, int, object)) {
			diag["range"] = span{position{0, 31}, position{0, 36}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			name := "main.tf"
			if tc.name == "json" {
				name += ".json"
			}
			uri := fileURI(filepath.Join(t.TempDir(), name))
			r, w := io.Pipe()
			defer w.Close()
			defer r.Close()
			out := make(frameSink, 10)
			done := make(chan error, 1)
			code, suggestion := "example", "name"
			switch tc.name {
			case "no suggestion":
				suggestion = ""
			case "invalid suggestion":
				suggestion = "name.invalid"
			case "undeclared reference", "undeclared resource":
				code = "TFCK_REFERENCE"
			case "language block type":
				code, suggestion = "TFCK_BLOCK", "validation"
			}
			go func() {
				done <- ServeContext(ctx, r, out, func(_ context.Context, _ string, files map[string][]byte) []Diagnostic {
					a := strings.Index(string(files[name]), tc.subject)
					if a < 0 {
						return nil
					}
					d := Diagnostic{File: name, Code: code, Message: "Unknown name.", Start: a, End: a + len(tc.subject),
						Expected: "declared name", Actual: "undeclared name", Suggestion: suggestion, ProviderMessage: "First line\nsecond line"}
					switch tc.name {
					case "relocated":
						d.File = "closed.tf"
						d.Related = []Location{{name, 1, a + 1, 1, d.End + 1}}
					case "conflicting suggestions":
						second := d
						second.Suggestion = "other"
						return []Diagnostic{d, second}
					}
					return []Diagnostic{d}
				})
			}()
			send := func(method string, id int, params object) {
				t.Helper()
				msg := object{"method": method, "params": params}
				if id != 0 {
					msg["id"] = id
				}
				b, _ := json.Marshal(msg)
				if _, err := fmt.Fprintf(w, "Content-Length: %d\r\n\r\n%s", len(b), b); err != nil {
					t.Fatal(err)
				}
			}
			receive := func() object {
				t.Helper()
				select {
				case frame := <-out:
					_, body, _ := strings.Cut(frame, "\r\n\r\n")
					var msg object
					if err := json.Unmarshal([]byte(body), &msg); err != nil || msg["error"] != nil {
						t.Fatal(body)
					}
					return msg
				case <-ctx.Done():
					t.Fatal(ctx.Err())
					return nil
				}
			}
			send("initialize", 1, object{"capabilities": object{"workspace": object{"workspaceEdit": object{"documentChanges": tc.versioned}}}})
			caps := receive()["result"].(object)["capabilities"].(object)
			if !reflect.DeepEqual(caps["codeActionProvider"], object{"codeActionKinds": []any{"quickfix"}}) {
				t.Fatal("missing quickfix capability", caps)
			}
			send("textDocument/didOpen", 0, object{"textDocument": object{"uri": uri, "version": 1, "text": tc.text}})
			diagnostics := receive()["params"].(object)["diagnostics"].([]any)
			diag := diagnostics[0].(object)
			wantMessage := "Unknown name.\nExpected: declared name\nActual: undeclared name\n"
			if suggestion != "" {
				wantMessage += "Suggestion: " + suggestion + "\n"
			}
			wantMessage += "Provider message: First line second line"
			if diag["code"] != code || diag["message"] != wantMessage {
				t.Fatal(diag)
			}
			if suggestion != "" && diag["data"].(object)["suggestion"] != suggestion {
				t.Fatal(diag)
			}
			p := object{"textDocument": object{"uri": uri}, "range": diag["range"], "context": object{"only": []string{"quickfix"}, "diagnostics": diagnostics}}
			if tc.adjust != nil {
				tc.adjust(p, diag, send)
			}
			send("textDocument/codeAction", 2, p)
			msg := receive()
			for msg["method"] == "textDocument/publishDiagnostics" {
				msg = receive()
			}
			actions, ok := msg["result"].([]any)
			if !ok || tc.want[1] == 0 && len(actions) != 0 || tc.want[1] != 0 && len(actions) != 1 {
				t.Fatal(msg)
			}
			if len(actions) != 0 {
				action := actions[0].(object)
				if action["title"] != "Replace with "+suggestion || action["kind"] != "quickfix" || action["isPreferred"] != true {
					t.Fatal(action)
				}
				start, end := tc.want[0], tc.want[1]
				line := float64(strings.Count(tc.text[:strings.Index(tc.text, tc.subject)], "\n"))
				edit := object{"newText": suggestion, "range": object{"start": object{"line": line, "character": float64(start)}, "end": object{"line": line, "character": float64(end)}}}
				want := object{"changes": object{uri: []any{edit}}}
				if tc.versioned {
					want = object{"documentChanges": []any{object{"textDocument": object{"uri": uri, "version": float64(1)}, "edits": []any{edit}}}}
				}
				if !reflect.DeepEqual(action["edit"], want) {
					t.Fatal(action["edit"], "want", want)
				}
			}
			send("exit", 0, nil)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
