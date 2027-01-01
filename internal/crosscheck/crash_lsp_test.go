package crosscheck

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/textproto"
	"net/url"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/lsp"
)

func crashURI(p string) string { return (&url.URL{Scheme: "file", Path: filepath.ToSlash(p)}).String() }

// crashLines splits a document as the protocol counts lines.
func crashLines(text string) []string {
	return strings.Split(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), "\n")
}

type crashPos struct{ Line, Character int }

// positions picks places at the boundaries of words, and one outside the text.
func (r *crashRun) positions(text string, n int) []crashPos {
	var all []crashPos
	for i, line := range crashLines(text) {
		col, word := 0, false
		for _, c := range line {
			now := c == '_' || c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
			if now != word || !now && c != ' ' {
				all = append(all, crashPos{i, col})
			}
			col, word = col+max(1, utf16.RuneLen(c)), now
		}
		all = append(all, crashPos{i, col})
	}
	if r.Only != "" {
		n = 60
	}
	if len(all) > n {
		r.rng.Shuffle(len(all), func(i, j int) { all[i], all[j] = all[j], all[i] })
		all = all[:n]
	}
	return append(all, []crashPos{{0, 0}, {-1, 0}, {0, -1}, {1 << 30, 0}, {0, 1 << 30}, {len(crashLines(text)), 0}}[r.rng.IntN(6)])
}

func (r *crashRun) analyzer(ctx context.Context, root string, files map[string][]byte) []lsp.Diagnostic {
	// The server calls this in a goroutine of its own, out of reach of step.
	defer func() {
		if p := recover(); p != nil {
			stack := string(debug.Stack())
			r.fail("panic", crashSite(stack), "%v\n%s", p, stack)
		}
	}()
	report, err := analysis.Analyze(ctx, analysis.Options{Root: root, Files: files, FixSources: true, IgnoreEnvironment: true, Provider: r.schema, Strict: r.Seed%2 == 0})
	if err != nil {
		return nil
	}
	var out []lsp.Diagnostic
	for _, d := range report.Diagnostics {
		g := d.Range
		v := lsp.Diagnostic{File: g.File, Code: d.Code, Severity: d.Severity, Message: d.Message, Line: g.Line, Column: g.Column, EndLine: g.EndLine, EndColumn: g.EndColumn,
			ID: d.ID, Certainty: d.Certainty, Address: d.Address, Expected: d.Expected, Actual: d.Actual, Suggestion: d.Suggestion, LinkInput: lsp.CanLinkInput(root, g.File, nil, false)}
		if call := d.ModuleCall; call.File != "" {
			v.ModuleCall = lsp.Location{File: call.File, Line: call.Line, Column: call.Column, EndLine: call.EndLine, EndColumn: call.EndColumn}
			v.ModuleSource = report.Sources[g.File]
		}
		for _, o := range d.Related {
			v.Related = append(v.Related, lsp.Location{File: o.File, Line: o.Line, Column: o.Column, EndLine: o.EndLine, EndColumn: o.EndColumn})
		}
		out = append(out, v)
	}
	return out
}

// session sends the messages and returns the answers by ID.
func (r *crashRun) session(messages []map[string]any) map[int]json.RawMessage {
	var in, out bytes.Buffer
	for _, m := range messages {
		m["jsonrpc"] = "2.0"
		b, _ := json.Marshal(m)
		fmt.Fprintf(&in, "Content-Length: %d\r\n\r\n%s", len(b), b)
	}
	err := lsp.Serve(&in, &out, func(root string, files map[string][]byte) []lsp.Diagnostic { return r.analyzer(r.ctx, root, files) })
	if err != nil {
		r.fail("protocol", "lsp.Serve", "%v", err)
	}
	answers := map[int]json.RawMessage{}
	br := bufio.NewReader(&out)
	for {
		h, err := textproto.NewReader(br).ReadMIMEHeader()
		if err != nil {
			break
		}
		n, _ := strconv.Atoi(h.Get("Content-Length"))
		b := make([]byte, n)
		if _, err := io.ReadFull(br, b); err != nil {
			break
		}
		var reply struct {
			ID     json.RawMessage
			Method string
			Result json.RawMessage
			Error  *struct {
				Code    int
				Message string
			}
		}
		if json.Unmarshal(b, &reply) != nil {
			r.fail("protocol", "lsp.Serve", "unreadable message %.300s", b)
			continue
		}
		if bytes.Contains(b, []byte("Expression evaluation unavailable")) {
			r.fail("recovered", "analysis.eval", "%.500s", b)
		}
		id, _ := strconv.Atoi(string(reply.ID))
		if reply.Method == "textDocument/publishDiagnostics" {
			var p struct {
				Params struct {
					URI         string
					Diagnostics []any
				}
			}
			if json.Unmarshal(b, &p) == nil && r.published != nil {
				r.published[p.Params.URI] = p.Params.Diagnostics
			}
		}
		switch {
		case reply.Method != "" || reply.ID == nil:
		case reply.Error != nil:
			if reply.Error.Code == -32603 {
				r.fail("protocol", "lsp.error", "%+v", *reply.Error)
			}
			answers[id] = json.RawMessage(fmt.Sprintf(`{"error":%d}`, reply.Error.Code))
		default:
			answers[id] = reply.Result
		}
	}
	return answers
}

// ranges checks every range and edit list in an answer against the documents.
func (r *crashRun) ranges(method string, v any, uri string, docs map[string]string) {
	less := func(a, b crashPos) bool { return a.Line < b.Line || a.Line == b.Line && a.Character < b.Character }
	inside := func(uri string, raw any) (start, end crashPos, ok bool) {
		b, _ := json.Marshal(raw)
		var g struct{ Start, End crashPos }
		if json.Unmarshal(b, &g) != nil {
			return start, end, false
		}
		if text, known := docs[uri]; known {
			lines := crashLines(text)
			for _, p := range []crashPos{g.Start, g.End} {
				if p.Line < 0 || p.Character < 0 || p.Line >= len(lines) || p.Character > len(utf16.Encode([]rune(lines[p.Line]))) {
					// The end of the document can be named as the next line.
					if p != (crashPos{len(lines), 0}) {
						r.fail("bounds", "lsp "+method, "%s in %q", b, text)
					}
				}
			}
		}
		if less(g.End, g.Start) {
			r.fail("bounds", "lsp "+method, "reversed %s in %q", b, docs[uri])
		}
		return g.Start, g.End, true
	}
	switch x := v.(type) {
	case map[string]any:
		if s, ok := x["uri"].(string); ok {
			uri = s
		}
		if td, ok := x["textDocument"].(map[string]any); ok {
			uri, _ = td["uri"].(string)
		}
		for _, k := range slices.Sorted(maps.Keys(x)) {
			switch k {
			case "range", "selectionRange":
				inside(uri, x[k])
			case "changes":
				files, _ := x[k].(map[string]any)
				for _, u := range slices.Sorted(maps.Keys(files)) {
					r.ranges(method, files[u], u, docs)
				}
			case "targetUri", "originSelectionRange":
			default:
				r.ranges(method, x[k], uri, docs)
			}
		}
	case []any:
		type edit struct{ start, end crashPos }
		var edits []edit
		for _, item := range x {
			if m, ok := item.(map[string]any); ok && m["newText"] != nil && m["range"] != nil {
				start, end, ok := inside(uri, m["range"])
				for _, o := range edits {
					if ok && less(start, o.end) && less(o.start, end) {
						oracle := "overlap"
						if o == (edit{start, end}) {
							oracle = "duplicate"
						}
						site := "lsp " + method
						if oracle == "duplicate" {
							site += r.twice
						}
						r.fail(oracle, site, "%v in %q", x, docs[uri])
					}
				}
				edits = append(edits, edit{start, end})
				continue
			}
			r.ranges(method, item, uri, docs)
		}
	}
}

// actions asks for code actions for the diagnostics that an editor session
// publishes, which it does when its input ends without a shutdown.
func (r *crashRun) actions(names []string) {
	docs := map[string]string{}
	var open []map[string]any
	for _, name := range names {
		u := crashURI(filepath.Join(r.root, name))
		docs[u] = strings.ToValidUTF8(r.Files[name], "\ufffd")
		open = append(open, map[string]any{"method": "textDocument/didOpen", "params": map[string]any{"textDocument": map[string]any{"uri": u, "version": 1, "text": r.Files[name]}}})
	}
	r.published = map[string][]any{}
	r.session(open)
	id := 0
	for _, u := range slices.Sorted(maps.Keys(r.published)) {
		for _, d := range r.published[u] {
			at, _ := d.(map[string]any)
			id++
			open = append(open, map[string]any{"id": id, "method": "textDocument/codeAction", "params": map[string]any{"textDocument": map[string]any{"uri": u}, "range": at["range"], "context": map[string]any{"diagnostics": []any{d}}}})
		}
	}
	r.published = nil
	answers := r.session(open)
	for i := 1; i <= id; i++ {
		var v any
		if json.Unmarshal(answers[i], &v) != nil {
			r.fail("protocol", "lsp unanswered textDocument/codeAction", "%v", open[len(names)+i-1])
		}
		r.ranges("textDocument/codeAction", v, "", docs)
	}
}

// serve drives a whole editor session: every request, then every document
// changed and changed back. The first and last answers must agree.
func (r *crashRun) serve() {
	var names []string
	for _, name := range slices.Sorted(maps.Keys(r.Files)) {
		if crashConfig(name) || strings.Contains(name, ".tfvars") || strings.HasSuffix(name, ".hcl") {
			names = append(names, name)
		}
	}
	if len(names) > 8 {
		names = names[:8]
	}
	docs := map[string]string{}
	for name, text := range r.Files {
		docs[crashURI(filepath.Join(r.root, name))] = strings.ToValidUTF8(text, "\ufffd") // As JSON delivers it.
	}
	var messages []map[string]any
	methods, sent := map[int]string{}, map[int]string{}
	id := 0
	note := func(method string, p any) { messages = append(messages, map[string]any{"method": method, "params": p}) }
	ask := func(method string, p map[string]any) {
		id++
		methods[id] = method
		b, _ := json.Marshal(p)
		sent[id] = string(b)
		messages = append(messages, map[string]any{"id": id, "method": method, "params": p})
	}
	ask("initialize", map[string]any{"rootUri": crashURI(r.root), "capabilities": map[string]any{"textDocument": map[string]any{"publishDiagnostics": map[string]any{"relatedInformation": true}}, "workspace": map[string]any{"didChangeWatchedFiles": map[string]any{"dynamicRegistration": true}}}})
	note("initialized", map[string]any{})
	for _, name := range names {
		note("textDocument/didOpen", map[string]any{"textDocument": map[string]any{"uri": crashURI(filepath.Join(r.root, name)), "version": 1, "text": r.Files[name]}})
	}
	type request struct {
		method string
		params map[string]any
	}
	var requests []request
	per := max(2, 10/max(1, len(names)))
	all := []string{"definition", "references", "documentHighlight", "prepareRename", "rename", "completion", "hover", "signatureHelp"}
	at := func(line, character int) map[string]any { return map[string]any{"line": line, "character": character} }
	empty := map[string]any{"diagnostics": []any{}}
	for _, name := range names {
		td := map[string]any{"uri": crashURI(filepath.Join(r.root, name))}
		for _, m := range []string{"documentSymbol", "documentLink", "formatting"} {
			requests = append(requests, request{"textDocument/" + m, map[string]any{"textDocument": td}})
		}
		for _, p := range r.positions(r.Files[name], per) {
			pos := at(p.Line, p.Character)
			methods := all
			if r.Only == "" {
				methods = []string{all[r.rng.IntN(len(all))], all[r.rng.IntN(len(all))], "rename", "completion"}
			}
			for _, m := range methods {
				requests = append(requests, request{"textDocument/" + m, map[string]any{"textDocument": td, "position": pos, "newName": []string{"next", "v0", "a.b", "", "é", "for"}[r.rng.IntN(6)*r.rng.IntN(2)], "context": map[string]any{"includeDeclaration": true}}})
			}
			requests = append(requests, request{"textDocument/codeAction", map[string]any{"textDocument": td, "range": map[string]any{"start": pos, "end": pos}, "context": empty}})
		}
		requests = append(requests, request{"textDocument/codeAction", map[string]any{"textDocument": td, "range": map[string]any{"start": at(0, 0), "end": at(1000, 0)}, "context": empty}})
	}
	requests = append(requests, request{"workspace/symbol", map[string]any{"query": ""}}, request{"workspace/symbol", map[string]any{"query": "v"}})
	rename := func(from, to string) {
		requests = append(requests, request{"workspace/willRenameFiles", map[string]any{"files": []any{map[string]any{"oldUri": crashURI(from), "newUri": crashURI(to)}}}})
	}
	for _, d := range r.dirs {
		rename(d, d+"-next")
		rename(d, filepath.Join(r.root, "deeper", "next"))
	}
	for _, name := range names {
		rename(filepath.Join(r.root, name), filepath.Join(r.root, "sub", name))
	}
	round := func() (first int) {
		first = id + 1
		for _, q := range requests {
			ask(q.method, q.params)
		}
		return first
	}
	first := round()
	r.rng = rand.New(rand.NewPCG(r.Seed, 99)) // The same changes while shrinking.
	g := crashGen{r.rng}
	for i, name := range names {
		td := map[string]any{"uri": crashURI(filepath.Join(r.root, name))}
		change := func(version int, c map[string]any) {
			note("textDocument/didChange", map[string]any{"textDocument": map[string]any{"uri": td["uri"], "version": version}, "contentChanges": []any{c}})
		}
		broken := g.mutateHCL(r.Files[name])
		change(2, map[string]any{"text": broken})
		for j, p := range r.positions(broken, 2) {
			pos := at(p.Line, p.Character)
			ask("textDocument/completion", map[string]any{"textDocument": td, "position": pos})
			change(3+j, map[string]any{"range": map[string]any{"start": pos, "end": at(p.Line+i%2, p.Character+3)}, "text": g.junk()})
		}
		ask("textDocument/documentSymbol", map[string]any{"textDocument": td})
		note("textDocument/didSave", map[string]any{"textDocument": td})
		change(100, map[string]any{"text": r.Files[name]})
	}
	last := round()
	for _, name := range names {
		u := crashURI(filepath.Join(r.root, name))
		note("workspace/didChangeWatchedFiles", map[string]any{"changes": []any{map[string]any{"uri": u}}})
		note("textDocument/didClose", map[string]any{"textDocument": map[string]any{"uri": u}})
	}
	// Notifications about files, folders and canceled requests.
	for _, name := range names {
		u := crashURI(filepath.Join(r.root, name))
		moved := crashURI(filepath.Join(r.root, "sub", name))
		note("workspace/didCreateFiles", map[string]any{"files": []any{map[string]any{"uri": u}}})
		note("textDocument/didOpen", map[string]any{"textDocument": map[string]any{"uri": u, "version": 1, "text": r.Files[name]}})
		note("workspace/didRenameFiles", map[string]any{"files": []any{map[string]any{"oldUri": u, "newUri": moved}}})
		note("workspace/didDeleteFiles", map[string]any{"files": []any{map[string]any{"uri": moved}}})
	}
	folder := []any{map[string]any{"uri": crashURI(r.root)}}
	note("workspace/didChangeWorkspaceFolders", map[string]any{"event": map[string]any{"added": folder, "removed": folder}})
	ask("workspace/symbol", map[string]any{"query": ""})
	note("$/cancelRequest", map[string]any{"id": id})
	ask("shutdown", map[string]any{})
	note("exit", nil)
	r.actions(names)
	answers := r.session(messages)
	for i := 1; i <= id; i++ {
		if _, ok := answers[i]; !ok {
			r.fail("protocol", "lsp unanswered "+methods[i], "%s", sent[i])
		}
	}
	for i := range requests {
		a, b := string(answers[first+i]), string(answers[last+i])
		method := methods[first+i]
		if a != b {
			r.fail("cache", "lsp "+method, "%s\n%s", sent[first+i], crashDiff(a, b))
		}
		var v any
		_ = json.Unmarshal(answers[first+i], &v)
		var p struct{ TextDocument struct{ URI string } }
		_ = json.Unmarshal([]byte(sent[first+i]), &p)
		r.ranges(method, v, p.TextDocument.URI, docs)
	}
}
