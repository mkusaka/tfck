package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Starting from a request that gets both actions, each case breaks one
// condition.
func TestCodeActionGuards(t *testing.T) {
	const source = "locals {\n  x = local.item.nmae\n}\n"
	doc := newDocument(source)
	uri := fileURI(filepath.Join(t.TempDir(), "main.tf"))
	b := buffer{uri, 1}
	at := strings.Index(source, ".nmae")
	raw := func(r span, guardFor buffer, code, suggestion string, edit func(object)) json.RawMessage {
		data := object{"suggestion": suggestion, "editGuard": editGuard(doc, guardFor, r, code, suggestion), "ignoreGuard": editGuard(doc, guardFor, r, code, ignoreAction)}
		item := object{"range": r, "source": "tfck", "code": code, "data": data}
		if edit != nil {
			edit(item)
		}
		out, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	whole := doc.extent(at, at+5)
	good := raw(whole, b, "TFCK_X", "name", nil)
	const fix, ignore = "Replace with name", "Ignore TFCK_X on this line"
	with := func(r span) []json.RawMessage { return []json.RawMessage{raw(r, b, "TFCK_X", "name", nil)} }
	changed := func(edit func(object)) []json.RawMessage {
		return []json.RawMessage{raw(whole, b, "TFCK_X", "name", edit)}
	}
	drop := func(key string) []json.RawMessage {
		return changed(func(o object) { delete(o["data"].(object), key) })
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range []struct {
		name, file, uri string
		ctx             context.Context
		b               buffer
		only            []string
		items           []json.RawMessage
		want            []string
	}{
		{name: "both", want: []string{fix, ignore}},
		{name: "all kinds", only: []string{""}, want: []string{fix, ignore}},
		{name: "repeated", items: []json.RawMessage{good, good}, want: []string{fix, ignore}},
		{name: "other document", uri: uri + "x"},
		{name: "not open", b: buffer{"", 1}, uri: "-", items: []json.RawMessage{raw(whole, buffer{"", 1}, "TFCK_X", "name", nil)}},
		{name: "JSON", file: "main.tf.json"},
		{name: "lockfile", file: ".terraform.lock.hcl"},
		{name: "canceled", ctx: canceled},
		{name: "not an object", items: []json.RawMessage{[]byte("[]"), good}, want: []string{fix, ignore}},
		{name: "no ignore guard", items: drop("ignoreGuard"), want: []string{fix}},
		{name: "no edit guard", items: drop("editGuard"), want: []string{ignore}},
		{name: "no identifier", items: []json.RawMessage{raw(whole, b, "TFCK_X", "a b", nil)}, want: []string{ignore}},
		{name: "older buffer", items: []json.RawMessage{raw(whole, buffer{uri, 2}, "TFCK_X", "name", nil)}},
		{name: "empty range", items: with(doc.extent(at, at))},
		{name: "reversed range", items: with(span{whole.End, whole.Start})},
		{name: "column past the line", items: with(span{whole.Start, position{1, 99}})},
		{name: "start outside", items: with(span{position{9, 0}, whole.End})},
		{name: "end outside", items: with(span{whole.Start, position{9, 0}})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var p params
			p.TextDocument.URI = uri
			if tc.uri != "" {
				p.TextDocument.URI = strings.TrimPrefix(tc.uri, "-")
			}
			p.Context.Only = tc.only
			p.Context.Diagnostics = tc.items
			if p.Context.Diagnostics == nil {
				p.Context.Diagnostics = []json.RawMessage{good}
			}
			if tc.b == (buffer{}) {
				tc.b = b
			}
			if tc.file == "" {
				tc.file = "main.tf"
			}
			if tc.ctx == nil {
				tc.ctx = t.Context()
			}
			var got []string
			for _, a := range codeActions(tc.ctx, tc.file, doc, tc.b, false, p) {
				got = append(got, a["title"].(string))
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// A comment is not offered where it would become part of a string or a comment.
func TestIgnoreText(t *testing.T) {
	for _, tc := range []struct {
		source string
		line   int
		want   string
	}{
		{"a = 1\n", 0, "# tfck:ignore TFCK_X\n"},
		{"b {\n\ta = 1\n}\n", 1, "\t# tfck:ignore TFCK_X\n"},
		{"a = <<EOT\n  text\nEOT\n", 1, ""},
		{"/*\n  a\n*/\n", 1, ""},
	} {
		if got := ignoreText(newDocument(tc.source), "main.tf", tc.line, "TFCK_X"); got != tc.want {
			t.Errorf("%q: %q", tc.source, got)
		}
	}
}

func TestLinkableInputNames(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"terraform.tfvars", "terraform.tfvars.json", "a.auto.tfvars", "a.auto.tfvars.json"} {
		if !CanLinkInput(root, name, nil, true) || CanLinkInput(root, name, nil, false) {
			t.Error("automatic input", name)
		}
	}
	for _, name := range []string{"prod.tfvars", "main.tf"} {
		if CanLinkInput(root, name, nil, true) || CanLinkInput(root, name, []string{"other"}, true) {
			t.Error("not an input of this run", name)
		}
	}
	for _, name := range []string{"", ".", "..", "a/b", "a\\b", "c:d", "a\x00b", "a\tb", string(filepath.Separator) + "a"} {
		if localName(name) || CanLinkInput(root, name, []string{name}, true) || inputDocument(root, name) != nil {
			t.Errorf("%q is not a local name", name)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "x"), []byte("text"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "d"), 0700); err != nil {
		t.Fatal(err)
	}
	if d := inputDocument(root, "x"); d == nil || d.text != "text" {
		t.Error("regular file", d)
	}
	for _, name := range []string{"d", "missing"} {
		if inputDocument(root, name) != nil {
			t.Error("read", name)
		}
	}
	if inputDocument(filepath.Join(root, "missing"), "x") != nil {
		t.Error("read below a missing root")
	}
}

func TestRenderedDetails(t *testing.T) {
	root := t.TempDir()
	const name = "main.tf"
	open := buffer{fileURI(filepath.Join(root, name)), 1}
	w := workspace{open: map[string]buffer{name: open}, docs: map[string]*document{name: newDocument("abc"), "closed.tf": newDocument("def")}}
	long := strings.Repeat("é", 120)
	_, item := w.render(root, Diagnostic{File: name, Code: "C", Severity: "info", Message: "M", ID: "i", Certainty: "c", Address: "a", Provider: "p", ProviderVersion: "v",
		Expected: long, Actual: long + "é", ProviderMessage: "a\u2028b\u2029c\td",
		Related: []Location{{File: "closed.tf", Line: 1, Column: 1, EndLine: 1, EndColumn: 2}, {File: "gone.tf"}}}, true)
	want := object{"id": "i", "certainty": "c", "address": "a", "provider": "p", "provider_version": "v", "expected": long, "actual": long + "é", "provider_message": "a\u2028b\u2029c\td"}
	if !reflect.DeepEqual(item["data"], want) || item["severity"] != 3 {
		t.Error("data", item)
	}
	if message := "M\nExpected: " + long + "\nActual: " + long + "...\nProvider message: a b c d"; item["message"] != message {
		t.Errorf("message %q", item["message"])
	}
	links := []object{{"location": object{"uri": fileURI(filepath.Join(root, "closed.tf")), "range": span{position{0, 0}, position{0, 1}}}, "message": "Related expression"}}
	if !reflect.DeepEqual(item["relatedInformation"], links) {
		t.Error("links", item["relatedInformation"])
	}
	if _, item := w.render(root, Diagnostic{File: name}, true); item["data"] != nil || item["relatedInformation"] != nil || item["severity"] != 1 {
		t.Error("plain finding", item)
	}
	// Only warnings of checks that a comment can silence carry the guard.
	for _, tc := range []struct {
		code, severity string
		want           bool
	}{
		{"TFCK_TRY", "warning", true}, {"TFCK-V001", "warning", true}, {"TFCK_TRY", "error", false}, {"TFCK_IGNORE", "warning", false},
		{"TFCK_CONFIG", "warning", false}, {"TFCK_ a", "warning", false}, {"other", "warning", false},
	} {
		_, item := w.render(root, Diagnostic{File: name, Code: tc.code, Severity: tc.severity}, false)
		data, _ := item["data"].(object)
		if got := data["ignoreGuard"] != nil; got != tc.want {
			t.Error(tc, got)
		}
	}
}

// A finding in a module outside the root appears there, or else at its call.
func TestRenderExternalModule(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	rel, err := filepath.Rel(root, filepath.Join(outside, "v.tf"))
	if err != nil {
		t.Fatal(err)
	}
	rel = filepath.ToSlash(rel)
	d := Diagnostic{File: rel, Code: "C", Line: 1, Column: 1, EndLine: 1, EndColumn: 2, ModuleSource: []byte("source"),
		ModuleCall: Location{"main.tf", 1, 2, 1, 3}}
	for _, tc := range []struct {
		folders []string
		open    bool
		change  func(*Diagnostic)
		want    string
	}{
		{folders: []string{outside}, want: rel + " 0"},
		{folders: []string{outside}, change: func(d *Diagnostic) { d.ModuleSource = nil }, want: "main.tf 1"},
		{folders: []string{outside}, change: func(d *Diagnostic) { d.ModuleCall = Location{} }},
		{want: "main.tf 1"},
		{open: true, change: func(d *Diagnostic) { d.ModuleCall.File = "other.tf" }},
		{change: func(d *Diagnostic) { d.ModuleCall.File = "../main.tf" }},
		{change: func(d *Diagnostic) { d.File = "child/v.tf" }},
	} {
		w := workspace{rootDir: resolvedDir(root), folders: tc.folders, open: map[string]buffer{}, docs: map[string]*document{"main.tf": newDocument("module"), "../main.tf": newDocument("x")}}
		if tc.open {
			w.open["main.tf"] = buffer{}
		}
		di := d
		if tc.change != nil {
			tc.change(&di)
		}
		got := ""
		if name, item := w.render(root, di, false); item != nil {
			got = fmt.Sprint(name, " ", item["range"].(span).Start.Character)
		}
		if got != tc.want {
			t.Errorf("%+v: got %q, want %q", di.ModuleCall, got, tc.want)
		}
	}
}

func TestPositionBounds(t *testing.T) {
	d := newDocument("ab\rc\r\nd\r")
	if !reflect.DeepEqual(d.lines, []int{0, 3, 6, 8}) {
		t.Fatal(d.lines)
	}
	for _, tc := range []struct {
		p    position
		want int
	}{
		{position{0, 9}, 2}, {position{1, 9}, 4}, {position{3, 9}, 8},
		{position{-1, 0}, -1}, {position{4, 0}, -1}, {position{0, -1}, -1},
	} {
		got, ok := d.offset(tc.p, true)
		if !ok {
			got = -1
		}
		if got != tc.want {
			t.Error(tc.p, got)
		}
	}
	if d.pos(4) != (position{1, 1}) || d.pos(5) != (position{1, 1}) {
		t.Error("position inside a line end", d.pos(4), d.pos(5))
	}
	for _, r := range []span{{position{9, 0}, position{0, 1}}, {position{0, 0}, position{9, 0}}, {position{0, 2}, position{0, 1}}} {
		if next, ok := d.apply([]change{{Range: &r, Text: "x"}}); ok || next != nil {
			t.Error("applied", r)
		}
	}
	// A finding that ends past the text covers one character.
	if got := newDocument("é!").diagnostic(Diagnostic{Line: 1, Column: 1, EndLine: 5, EndColumn: 1}); got != (span{position{0, 0}, position{0, 1}}) {
		t.Error(got)
	}
}

func TestSignature(t *testing.T) {
	for _, tc := range []struct {
		source, label string
		active        int
	}{
		{"x = lookup(|", "lookup(", 0},
		{"x = lookup(a, [1, 2], |", "lookup(", 2},
		{"x = lookup(a, b, c, d, e, |", "lookup(", 2},
		{"x = lookup({ a = 1, b = 2 }, |", "lookup(", 1},
		{"x = join(max(1, 2), |", "join(separator: string, lists...: list of string)", 1},
		{"x = upper([a, b|", "upper(str: string)", 0},
		{"x = upper({ a = 1, b|", "upper(str: string)", 0},
		{"x = unknown(|", "", 0},
		{"x = 1|", "", 0},
		{"x = upper(" + strings.Repeat(" ", 5000) + "|", "upper(str: string)", 0},
		{"x = lookup(\"a,(b\", |", "lookup(", 1},
		{"x = lookup(\"a,b|", "lookup(", 0},
		{"x = lookup(\"${upper(a)},\", |", "lookup(", 1},
		{"x = lookup(a, \"${b|", "lookup(", 1},
		{"x = lookup(a, /* , ( */ |", "lookup(", 1},
		{"(|", "", 0},
	} {
		before, after, _ := strings.Cut(tc.source, "|")
		doc := newDocument(before + after)
		got, _ := signature(doc, params{Position: doc.pos(len(before))}).(object)
		if tc.label == "" {
			if got != nil {
				t.Error(tc.source, got)
			}
			continue
		}
		if got == nil || !strings.HasPrefix(got["signatures"].([]object)[0]["label"].(string), tc.label) || got["activeParameter"] != tc.active {
			t.Error(before, got)
			continue
		}
		var params []string
		for _, p := range got["signatures"].([]object)[0]["parameters"].([]object) {
			params = append(params, p["label"].(string))
		}
		label := got["signatures"].([]object)[0]["label"].(string)
		if !strings.HasSuffix(label, "("+strings.Join(params, ", ")+")") || tc.label == "lookup(" && len(params) != 3 {
			t.Error(tc.source, params)
		}
	}
}
