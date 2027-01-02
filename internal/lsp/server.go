package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type object = map[string]any
type params struct {
	TextDocument struct {
		URI     string
		Text    string
		Version int
	}
	Changes        []struct{ URI string }
	Files          []fileChange
	ContentChanges []change
	Position       position
	Query          string
	NewName        string
	Context        struct {
		IncludeDeclaration bool
		Only               []string
		Diagnostics        []json.RawMessage
	}
}
type message struct {
	Method string
	ID     json.RawMessage
	Params json.RawMessage
}

var invalid = errors.New("invalid LSP frame")

func readFrame(r *bufio.Reader) ([]byte, error) {
	size := -1
	for range 32 {
		raw, prefix, e := r.ReadLine()
		if e != nil {
			return nil, e
		}
		if prefix {
			return nil, invalid
		}
		if len(raw) == 0 {
			if size < 0 || size > 32<<20 {
				return nil, invalid
			}
			b := make([]byte, size)
			_, e = io.ReadFull(r, b)
			return b, e
		}
		k, v, _ := strings.Cut(string(raw), ":")
		if strings.EqualFold(k, "content-length") {
			if size != -1 {
				return nil, invalid
			}
			size, e = strconv.Atoi(strings.TrimSpace(v))
			if e != nil {
				return nil, invalid
			}
		}
	}
	return nil, invalid
}

type stream struct {
	mu           sync.Mutex
	w            io.Writer
	err          error
	publications map[string]diagnosticPublication
}

func (s *stream) send(v object) {
	s.sendContext(context.Background(), v)
}
func encodeMessage(v object) ([]byte, error) {
	v["jsonrpc"] = "2.0"
	return json.Marshal(v)
}
func (s *stream) sendContext(ctx context.Context, v object) {
	b, e := encodeMessage(v)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil || ctx.Err() != nil {
		return
	}
	s.write(b, e)
}
func (s *stream) write(b []byte, e error) {
	if e != nil {
		s.err = e
		return
	}
	_, s.err = fmt.Fprintf(s.w, "Content-Length: %d\r\n\r\n%s", len(b), b)
}
func (s *stream) fail(id json.RawMessage, code int, msg string) {
	s.send(object{"id": id, "error": object{"code": code, "message": msg}})
}
func filePath(uri string) string {
	path := localURIPath(uri)
	if !isConfig(path) && !IsInput(path) && filepath.Base(path) != ".terraform.lock.hcl" {
		return ""
	}
	return path
}

func localURIPath(uri string) string {
	u, e := url.Parse(uri)
	if e != nil || u.Scheme != "file" || u.Host != "" && u.Host != "localhost" || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	path := u.Path
	if runtime.GOOS == "windows" {
		path = strings.TrimPrefix(path, "/")
	}
	path = filepath.FromSlash(path)
	if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return ""
	}
	return filepath.Clean(path)
}
func fileURI(path string) string {
	path = filepath.ToSlash(path)
	if runtime.GOOS == "windows" {
		path = "/" + path
	}
	return (&url.URL{Scheme: "file", Path: path}).String()
}

type buffer struct {
	uri     string
	version int
}
type workspace struct {
	snap     *snapshot
	docs     map[string]*document
	open     map[string]buffer
	linked   map[string]buffer
	rootDir  string
	folders  []string
	external map[string]string
	cancel   context.CancelFunc
}

func (w *workspace) refresh(root string) {
	docs := make(map[string]*document)
	for name := range w.open {
		docs[name] = w.docs[name]
	}
	items, _ := os.ReadDir(root)
	for _, item := range items {
		name := item.Name()
		if _, ok := w.open[name]; ok || item.IsDir() || !isConfig(name) || strings.HasPrefix(name, ".") {
			continue
		}
		if b, e := os.ReadFile(filepath.Join(root, name)); e == nil {
			docs[name] = newDocument(string(b))
		}
	}
	w.docs = docs
	// Drop cached files removed on disk at a refresh boundary.
	w.snap = newSnapshot()
}
func (w *workspace) commit() {
	edits := make(map[string]any, len(w.docs))
	for name, d := range w.docs {
		edits[name] = d
	}
	w.snap = w.snap.With(edits)
}
func (w *workspace) files() map[string][]byte {
	files := make(map[string][]byte, len(w.docs))
	for name, d := range w.docs {
		files[name] = []byte(d.text)
	}
	return files
}
func capabilities() object {
	return object{"capabilities": object{
		"positionEncoding": "utf-16",
		"workspace":        fileOperations(),
		"textDocumentSync": object{"openClose": true, "change": 2, "save": true},
		"hoverProvider":    true, "definitionProvider": true, "referencesProvider": true,
		"documentSymbolProvider": true, "renameProvider": object{"prepareProvider": true},
		"completionProvider":        object{"triggerCharacters": []string{".", "\""}},
		"documentHighlightProvider": true, "workspaceSymbolProvider": true, "documentFormattingProvider": true,
		"documentLinkProvider": object{}, "signatureHelpProvider": object{"triggerCharacters": []string{"(", ","}},
		"codeActionProvider": object{"codeActionKinds": []string{quickFix}},
	}}
}

// Serve accepts LSP over Content-Length framed JSON-RPC. The analyzer runs
// serially and receives one module's complete source overlay per revision.
// Finite replay streams drain outstanding work at EOF.
func Serve(in io.Reader, out io.Writer, analyze func(string, map[string][]byte) []Diagnostic) error {
	return serve(context.Background(), in, out, true, func(_ context.Context, root string, files map[string][]byte) []Diagnostic {
		if analyze == nil {
			return nil
		}
		return analyze(root, files)
	}, nil, nil)
}

// Analyzer reports diagnostics for one complete immutable module overlay.
type Analyzer func(context.Context, string, map[string][]byte) []Diagnostic

// ProviderSession starts optional background validation without blocking. A nil
// validation result keeps the static set. Cleanup runs after all passes return.
type ProviderSession func(context.Context, func(string)) (Analyzer, func())

const providerEditIdle = 350 * time.Millisecond

// An inherited stdin may use a blocking syscall that closing the descriptor
// cannot interrupt. Read exactly one frame at a time so a clean exit never
// starts a read on the next owner's stream.
func nextFrame(ctx context.Context, r *bufio.Reader) ([]byte, error) {
	if ctx.Done() == nil {
		return readFrame(r)
	}
	type result struct {
		body []byte
		err  error
	}
	done := make(chan result, 1)
	go func() {
		body, err := readFrame(r)
		done <- result{body, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case f := <-done:
		return f.body, f.err
	}
}

// ServeContext cancels the analyzer when an edit supersedes its inputs.
// External cancellation closes a closable input to release a pending read.
// Non-closable inputs may keep that read alive until their next frame or EOF.
func ServeContext(parent context.Context, in io.Reader, out io.Writer, analyze Analyzer) error {
	return serve(parent, in, out, false, analyze, nil, nil)
}

// ServeWithProviders publishes static diagnostics before running a provider pass.
func ServeWithProviders(parent context.Context, in io.Reader, out io.Writer, analyze Analyzer, start ProviderSession, arguments Completer) error {
	return serve(parent, in, out, false, analyze, start, arguments)
}

// server is one editor session. The goroutine that reads messages owns the
// workspaces. Analyses and answers run in the background on copies.
type server struct {
	*stream
	ctx  context.Context // Ends with the session.
	stop context.CancelFunc

	analyze, validate Analyzer
	arguments         Completer
	closeProviders    func()

	workspaces projects
	folders    map[string]bool
	stopped    bool // After a shutdown request.

	// What the client supports.
	dynamicWatch, relatedInformation, documentChanges bool

	work     sync.WaitGroup
	analysis sync.Mutex // One analysis at a time.
	mu       sync.Mutex // Guards active.
	active   map[string]context.CancelFunc
}

func serve(transport context.Context, in io.Reader, out io.Writer, drainEOF bool, analyze Analyzer, start ProviderSession, arguments Completer) error {
	if input, ok := in.(io.Closer); ok {
		stop := context.AfterFunc(transport, func() { _ = input.Close() })
		defer stop()
	}
	s := &server{stream: &stream{w: out, publications: map[string]diagnosticPublication{}}, analyze: analyze, arguments: arguments,
		closeProviders: func() {}, workspaces: projects{}, folders: map[string]bool{}, active: map[string]context.CancelFunc{}}
	s.ctx, s.stop = context.WithCancel(transport)
	if start != nil {
		var cleanup func()
		s.validate, cleanup = start(s.ctx, func(msg string) {
			s.sendContext(s.ctx, object{"method": "window/logMessage", "params": object{"type": 2, "message": msg}})
		})
		s.closeProviders = sync.OnceFunc(cleanup)
	}
	defer s.closeProviders()
	defer s.work.Wait()
	defer s.stop()
	r := bufio.NewReader(in)
	for {
		frame, err := nextFrame(transport, r)
		if s.ctx.Err() != nil {
			return s.ctx.Err()
		}
		if errors.Is(err, io.EOF) {
			if !drainEOF {
				s.stop()
			}
			break
		}
		if err != nil {
			return err
		}
		var msg message
		if json.Unmarshal(frame, &msg) != nil {
			s.fail(nil, -32700, "Invalid JSON")
			continue
		}
		if msg.Method == "exit" {
			s.stop()
			break
		}
		s.handle(msg)
	}
	s.work.Wait()
	return s.err
}

func (s *server) handle(msg message) {
	if s.stopped {
		if msg.ID != nil {
			s.fail(msg.ID, -32600, "Server shut down")
		}
		return
	}
	switch msg.Method {
	case "": // A client's response to a registration.
	case "shutdown":
		s.shutdown(msg.ID)
	case "initialize", "initialized", "workspace/didChangeWorkspaceFolders", "$/cancelRequest":
		s.session(msg)
	default:
		var p params
		if json.Unmarshal(msg.Params, &p) != nil {
			if msg.ID != nil {
				s.fail(msg.ID, -32602, "Invalid parameters")
			}
			return
		}
		switch msg.Method {
		case "workspace/didChangeWatchedFiles", "workspace/didCreateFiles", "workspace/didDeleteFiles", "workspace/didRenameFiles":
			s.filesChanged(msg.Method, p)
		case "workspace/symbol", "workspace/willRenameFiles":
			s.answerWorkspace(msg, p)
		default:
			s.document(msg, p)
		}
	}
}

func (s *server) shutdown(id json.RawMessage) {
	s.stopped = true
	// Cancel background diagnostics before waiting for earlier responses.
	for _, w := range s.workspaces {
		if w.cancel != nil {
			w.cancel()
		}
	}
	s.work.Wait()
	s.closeProviders()
	s.send(object{"id": id, "result": nil})
}

// session handles what concerns the client or its folders as a whole.
func (s *server) session(msg message) {
	id := msg.ID
	switch msg.Method {
	case "initialized":
		if s.dynamicWatch {
			watchers := make([]object, 0, len(patterns))
			for _, glob := range patterns {
				watchers = append(watchers, object{"globPattern": glob, "kind": 7})
			}
			registration := object{"id": "tfck-watch", "method": "workspace/didChangeWatchedFiles", "registerOptions": object{"watchers": watchers}}
			s.send(object{"id": "tfck-register", "method": "client/registerCapability", "params": object{"registrations": []object{registration}}})
		}
	case "initialize":
		var init struct {
			RootURI          string
			WorkspaceFolders []struct{ URI string }
			Capabilities     struct {
				TextDocument struct {
					PublishDiagnostics struct{ RelatedInformation bool }
				}
				Workspace struct {
					DidChangeWatchedFiles struct{ DynamicRegistration bool }
					WorkspaceEdit         struct{ DocumentChanges bool }
				}
			}
		}
		if json.Unmarshal(msg.Params, &init) == nil {
			for _, folder := range init.WorkspaceFolders {
				if dir := localURIPath(folder.URI); dir != "" {
					s.folders[dir] = true
				}
			}
			if dir := localURIPath(init.RootURI); init.WorkspaceFolders == nil && dir != "" {
				s.folders[dir] = true
			}
			s.dynamicWatch = init.Capabilities.Workspace.DidChangeWatchedFiles.DynamicRegistration
			s.relatedInformation = init.Capabilities.TextDocument.PublishDiagnostics.RelatedInformation
			s.documentChanges = init.Capabilities.Workspace.WorkspaceEdit.DocumentChanges
		}
		s.send(object{"id": id, "result": capabilities()})
	case "workspace/didChangeWorkspaceFolders":
		var change struct {
			Event struct{ Added, Removed []struct{ URI string } }
		}
		if json.Unmarshal(msg.Params, &change) == nil {
			for _, folder := range change.Event.Removed {
				delete(s.folders, localURIPath(folder.URI))
			}
			for _, folder := range change.Event.Added {
				if dir := localURIPath(folder.URI); dir != "" {
					s.folders[dir] = true
				}
			}
			for dir, w := range s.workspaces {
				s.schedule(w, dir, false)
			}
		}
	case "$/cancelRequest":
		var p struct{ ID json.RawMessage }
		if json.Unmarshal(msg.Params, &p) == nil {
			s.mu.Lock()
			if stop := s.active[string(p.ID)]; stop != nil {
				stop()
			}
			s.mu.Unlock()
		}
	}
}

// schedule analyzes a root in the background, after an edit with some delay.
func (s *server) schedule(w *workspace, root string, edit bool) {
	if w.cancel != nil {
		w.cancel()
	}
	w.commit()
	ctx, cancel := context.WithCancel(s.ctx)
	w.cancel = cancel
	related := s.relatedInformation
	revision := s.workspaces.overlay(root)
	revision.folders = slices.Sorted(maps.Keys(s.folders))
	var providerAt time.Time
	if edit && s.validate != nil {
		providerAt = time.Now().Add(providerEditIdle)
	}
	s.work.Go(func() {
		// Let interactive requests run before a full analysis. A short burst
		// of keystrokes produces diagnostics for only the last revision.
		if edit {
			select {
			case <-ctx.Done():
				return
			case <-time.After(15 * time.Millisecond):
			}
		}
		s.analysis.Lock()
		if ctx.Err() != nil {
			s.analysis.Unlock()
			return
		}
		files := revision.files()
		var ds []Diagnostic
		if s.analyze != nil {
			ds = s.analyze(ctx, root, files)
		}
		static := revision.diagnosticSets(ctx, root, ds, related)
		s.publish(ctx, root, static, false)
		s.analysis.Unlock()
		if s.validate == nil || ctx.Err() != nil {
			return
		}
		if wait := time.Until(providerAt); wait > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
		if ds := s.validate(ctx, root, files); ds != nil {
			static = revision.diagnosticSets(ctx, root, ds, related)
		}
		s.publish(ctx, root, static, true)
	})
}

// respond answers a request in the background until it is canceled.
func (s *server) respond(id json.RawMessage, ctx context.Context, stop context.CancelFunc, answer func() (any, int)) {
	s.mu.Lock()
	if s.active[string(id)] != nil {
		s.mu.Unlock()
		stop()
		s.fail(id, -32600, "Duplicate request ID")
		return
	}
	s.active[string(id)] = stop
	s.mu.Unlock()
	s.work.Go(func() {
		defer func() { s.mu.Lock(); delete(s.active, string(id)); s.mu.Unlock(); stop() }()
		result, code := answer()
		if ctx.Err() != nil {
			s.fail(id, -32800, "Request cancelled")
			return
		}
		if code != 0 {
			s.fail(id, code, "Unsupported request or invalid parameters")
			return
		}
		s.send(object{"id": id, "result": result})
	})
}

func (s *server) filesChanged(method string, p params) {
	dirs := s.workspaces.fileChanges(s.stream, method, p)
	affected := s.workspaces.affected(dirs)
	if p.changesRules() {
		affected = s.workspaces
	}
	for dir, w := range affected {
		if _, changed := dirs[dir]; changed {
			w.refresh(dir)
		}
		s.schedule(w, dir, false)
	}
}

func (s *server) answerWorkspace(msg message, p params) {
	id := msg.ID
	ctx, stop := context.WithCancel(s.ctx)
	view := s.workspaces.project(ctx, slices.Sorted(maps.Keys(s.folders)))
	s.respond(id, ctx, stop, func() (any, int) {
		if msg.Method == "workspace/symbol" {
			return view.search(p.Query), 0
		}
		return view.renameFiles(p.Files), 0
	})
}

func (s *server) document(msg message, p params) {
	path := filePath(p.TextDocument.URI)
	if path == "" {
		if msg.ID != nil {
			s.fail(msg.ID, -32601, "Unsupported method or document")
		}
		return
	}
	root, name := filepath.Dir(path), filepath.Base(path)
	if msg.ID == nil {
		s.documentChanged(msg.Method, path, p)
		return
	}
	w := s.workspaces[root]
	if w == nil || w.docs[name] == nil {
		s.fail(msg.ID, -32602, "Document is not open")
		return
	}
	s.answerDocument(msg, root, name, w, p)
}

func (s *server) documentChanged(method, path string, p params) {
	root, name := filepath.Dir(path), filepath.Base(path)
	w := s.workspaces[root]
	switch method {
	case "textDocument/didOpen":
		w = s.workspaces.get(root)
		w.docs[name] = newDocument(p.TextDocument.Text)
		w.open[name] = buffer{p.TextDocument.URI, p.TextDocument.Version}
		w.refresh(root)
	case "textDocument/didChange":
		if w == nil || w.open[name].uri == "" || p.TextDocument.Version <= w.open[name].version {
			return
		}
		edited, ok := w.docs[name].apply(p.ContentChanges)
		if !ok {
			return
		}
		if w.cancel != nil {
			w.cancel()
		}
		w.docs[name] = edited
		w.open[name] = buffer{p.TextDocument.URI, p.TextDocument.Version}
	case "textDocument/didSave":
		if w == nil {
			return
		}
		w.refresh(root)
	case "textDocument/didClose":
		if d, _ := s.workspaces.closeFile(s.stream, path); d == nil {
			return
		}
		if s.workspaces[root] != nil {
			w.refresh(root)
		}
	default:
		return
	}
	for dir, target := range s.workspaces.affected(map[string]bool{root: isConfig(name)}) {
		s.schedule(target, dir, method == "textDocument/didChange")
	}
}

func (s *server) answerDocument(msg message, root, name string, w *workspace, p params) {
	id, arguments := msg.ID, s.arguments
	snap, names := w.snap, slices.Sorted(maps.Keys(w.docs))
	open := maps.Clone(w.open)
	doc, versioned := w.docs[name], s.documentChanges
	var overlay func() map[string][]byte
	if arguments != nil && msg.Method == "textDocument/completion" {
		revision := s.workspaces.overlay(root)
		overlay = revision.files
	}
	ctx, stop := context.WithCancel(s.ctx)
	view := s.workspaces.project(ctx, slices.Sorted(maps.Keys(s.folders)))
	s.respond(id, ctx, stop, func() (any, int) {
		switch msg.Method {
		case "textDocument/codeAction":
			return codeActions(ctx, name, doc, open[name], versioned, p), 0
		case "textDocument/formatting":
			return format(name, doc), 0
		case "textDocument/signatureHelp":
			return signature(doc, p), 0
		case "textDocument/documentLink":
			return view.links(root, name), 0
		case "textDocument/definition", "textDocument/references", "textDocument/documentHighlight", "textDocument/rename", "textDocument/prepareRename":
			return view.navigate(msg.Method, root, name, p)
		case "textDocument/completion":
			if items := view.completeOutput(root, name, p); items != nil {
				return items, 0
			}
		case "textDocument/hover":
			if found := view.hover(root, name, p); found != nil {
				return found, 0
			}
		}
		items, whole := completeArgument(arguments, msg.Method, root, name, doc, p, overlay)
		if whole {
			return items, 0
		}
		m, err := loadModule(ctx, snap, names)
		if err != nil {
			return nil, 0
		}
		result, code := m.request(msg.Method, root, name, open, p)
		if more, ok := result.([]object); ok && len(items) > 0 {
			result = append(items, more...)
		}
		return result, code
	})
}

func (m *module) request(method, root, name string, open map[string]buffer, p params) (any, int) {
	idx := m.files[name]
	if name == ".terraform.lock.hcl" {
		return nil, 0
	}
	if method == "textDocument/documentSymbol" {
		result := []object{}
		for _, s := range idx.symbols {
			if s.decl {
				r := idx.extent(s.start, s.end)
				result = append(result, object{"name": s.name, "range": r, "selectionRange": r, "kind": symbolKind(s.name)})
			}
		}
		return result, 0
	}
	pos, ok := idx.offset(p.Position, true)
	if !ok {
		return nil, -32602
	}
	switch method {
	case "textDocument/completion":
		return m.completion(idx, pos), 0
	case "textDocument/hover":
	default:
		return nil, -32601
	}
	var target symbol
	for _, s := range idx.symbols {
		if s.start <= pos && pos <= s.end {
			target = s
			break
		}
	}
	if method == "textDocument/hover" {
		a := len(strings.TrimRightFunc(idx.text[:pos], func(c rune) bool { return !separator(c) }))
		b := pos + len(idx.text[pos:]) - len(strings.TrimLeftFunc(idx.text[pos:], func(c rune) bool { return !separator(c) }))
		path := idx.text[a:b]
		if target.decl || idx.input && target.name != "" {
			path = target.name
			a = target.start
			b = target.end
		}
		if target.name == "" && (!strings.HasPrefix(path, "each.") && !strings.HasPrefix(path, "local.") && !strings.HasPrefix(path, "var.")) {
			return nil, 0
		}
		if target.decl && target.expr != nil || strings.HasPrefix(path, "local.") || strings.HasPrefix(path, "var.") || strings.HasPrefix(path, "each.") {
			t := m.describe(idx, pos, path)
			value := path + " : " + t.FriendlyName()
			if detail := m.metadata(path); detail != "" {
				value += "\n" + detail
			}
			return object{"range": idx.extent(a, b), "contents": object{"kind": "plaintext", "value": value}}, 0
		}
		return nil, 0
	}
	return nil, 0
}

func completeArgument(arguments Completer, method, root, name string, doc *document, p params, overlay func() map[string][]byte) (items []object, whole bool) {
	if overlay == nil || !strings.HasSuffix(name, ".tf") || method != "textDocument/completion" {
		return nil, false
	}
	pos, ok := doc.offset(p.Position, true)
	if !ok {
		return nil, false
	}
	return complete(doc, pos, func(text, kind string, labels, path []string) []Argument {
		files := overlay()
		files[name] = []byte(text)
		return arguments(root, files, kind, labels, path)
	})
}
