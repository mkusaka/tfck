package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func providerTransport(t *testing.T, start ProviderSession) (func(string, int, object), func() object, context.CancelFunc, *io.PipeWriter, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	r, w := io.Pipe()
	out := make(frameSink, 32)
	done := make(chan error, 1)
	go func() {
		done <- ServeWithProviders(ctx, r, out, func(_ context.Context, _ string, _ map[string][]byte) []Diagnostic {
			return []Diagnostic{{File: "main.tf", Code: "STATIC", Message: "Static finding"}}
		}, start, nil)
	}()
	t.Cleanup(func() { cancel(); w.Close(); r.Close() })
	return func(method string, id int, p object) {
			t.Helper()
			msg := object{"method": method, "params": p}
			if id != 0 {
				msg["id"] = id
			}
			b, _ := json.Marshal(msg)
			if _, err := fmt.Fprintf(w, "Content-Length: %d\r\n\r\n%s", len(b), b); err != nil {
				t.Fatal(err)
			}
		}, func() object {
			t.Helper()
			select {
			case frame := <-out:
				_, body, _ := strings.Cut(frame, "\r\n\r\n")
				var msg object
				if json.Unmarshal([]byte(body), &msg) != nil {
					t.Fatal("invalid server message")
				}
				return msg
			case <-time.After(5 * time.Second):
				t.Fatal("no server message")
				return nil
			}
		}, cancel, w, done
}

func awaitProvider(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("provider operation did not finish")
	}
}

func TestProviderPassDoesNotBlockOrPublishStaleDiagnostics(t *testing.T) {
	started, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	start := func(context.Context, func(string)) (Analyzer, func()) {
		n := 0 // Only the non-stale passes use this counter, in protocol order.
		return func(ctx context.Context, _ string, files map[string][]byte) []Diagnostic {
			static := Diagnostic{File: "main.tf", Code: "STATIC", Message: "Static finding"}
			if strings.Contains(string(files["main.tf"]), "old") {
				close(started)
				<-ctx.Done()
				close(canceled)
				select {
				case <-release:
				case <-t.Context().Done():
				}
				return []Diagnostic{static, {File: "main.tf", Code: "STALE", Message: "Stale result"}}
			}
			n++
			if n == 2 {
				return []Diagnostic{static, {File: "main.tf", Code: "SAVED", Message: "Updated live finding"}}
			}
			return []Diagnostic{static, {File: "main.tf", Code: "LIVE", Message: "Live finding"}}
		}, func() {}
	}
	send, receive, _, _, done := providerTransport(t, start)
	uri := fileURI(filepath.Join(t.TempDir(), "main.tf"))
	doc := func(version int, text string) object { return object{"uri": uri, "version": version, "text": text} }
	report := func(version int, codes ...string) {
		t.Helper()
		msg := receive()
		p, _ := msg["params"].(object)
		ds, _ := p["diagnostics"].([]any)
		if msg["method"] != "textDocument/publishDiagnostics" || p["version"] != float64(version) || len(ds) != len(codes) {
			t.Fatalf("unexpected publication: %v", msg)
		}
		for i, code := range codes {
			if ds[i].(object)["code"] != code {
				t.Fatalf("unexpected diagnostics: %v", ds)
			}
		}
	}
	send("textDocument/didOpen", 0, object{"textDocument": doc(1, "locals { old = 1 }")})
	report(1, "STATIC")
	awaitProvider(t, started)
	for i, method := range []string{"textDocument/hover", "textDocument/completion"} {
		send(method, i+1, object{"textDocument": doc(1, ""), "position": position{0, 10}})
		if msg := receive(); msg["id"] != float64(i+1) || msg["error"] != nil {
			t.Fatalf("interactive request failed while provider was busy: %v", msg)
		}
	}
	editedAt := time.Now()
	send("textDocument/didChange", 0, object{"textDocument": doc(2, ""), "contentChanges": []change{{Text: "locals { current = 1 }"}}})
	awaitProvider(t, canceled)
	report(2, "STATIC")
	close(release)
	report(2, "STATIC", "LIVE")
	if time.Since(editedAt) < providerEditIdle {
		t.Fatal("provider pass did not wait for edits to settle")
	}
	send("textDocument/didSave", 0, object{"textDocument": doc(2, "")})
	report(2, "STATIC", "SAVED")
	send("shutdown", 3, nil)
	if msg := receive(); msg["id"] != float64(3) || msg["error"] != nil {
		t.Fatalf("duplicate, stale, or flickering diagnostics: %v", msg)
	}
	send("exit", 0, nil)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestUnavailableProviderKeepsStaticDiagnostics(t *testing.T) {
	const reason = "Provider registry.example/test/sample: installed package is missing for this platform"
	start := func(_ context.Context, log func(string)) (Analyzer, func()) {
		reported := false
		return func(context.Context, string, map[string][]byte) []Diagnostic {
			if !reported {
				reported = true
				log(reason)
			}
			return nil
		}, func() {}
	}
	send, receive, _, _, done := providerTransport(t, start)
	uri := fileURI(filepath.Join(t.TempDir(), "main.tf"))
	send("textDocument/didOpen", 0, object{"textDocument": object{"uri": uri, "version": 1}})
	if msg := receive(); msg["method"] != "textDocument/publishDiagnostics" {
		t.Fatal(msg)
	}
	if msg := receive(); msg["method"] != "window/logMessage" || msg["params"].(object)["message"] != reason {
		t.Fatal(msg)
	}
	send("textDocument/didChange", 0, object{"textDocument": object{"uri": uri, "version": 2}, "contentChanges": []change{{Text: "locals { current = 1 }"}}})
	if msg := receive(); msg["method"] != "textDocument/publishDiagnostics" || msg["params"].(object)["version"] != float64(2) {
		t.Fatalf("static diagnostics stopped or duplicated: %v", msg)
	}
	send("exit", 0, nil)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestProviderPassStopsWithTransport(t *testing.T) {
	for _, method := range []string{"shutdown", "exit", "eof", "interrupt"} {
		t.Run(method, func(t *testing.T) {
			started, closed := make(chan struct{}), make(chan struct{})
			start := func(context.Context, func(string)) (Analyzer, func()) {
				return func(ctx context.Context, _ string, _ map[string][]byte) []Diagnostic {
					close(started)
					<-ctx.Done()
					return []Diagnostic{{File: "main.tf", Code: "LATE"}}
				}, func() { close(closed) }
			}
			send, receive, interrupt, w, done := providerTransport(t, start)
			uri := fileURI(filepath.Join(t.TempDir(), "main.tf"))
			send("textDocument/didOpen", 0, object{"textDocument": object{"uri": uri, "version": 1}})
			if msg := receive(); msg["method"] != "textDocument/publishDiagnostics" {
				t.Fatal(msg)
			}
			awaitProvider(t, started)
			switch method {
			case "shutdown":
				send("shutdown", 1, nil)
				if msg := receive(); msg["id"] != float64(1) {
					t.Fatalf("diagnostics during shutdown: %v", msg)
				}
				select {
				case <-closed:
				default:
					t.Fatal("shutdown acknowledged before provider cleanup")
				}
				send("exit", 0, nil)
			case "exit":
				send("exit", 0, nil)
			case "eof":
				w.Close()
			case "interrupt":
				interrupt()
			}
			awaitProvider(t, closed)
			if err := <-done; (method == "interrupt" && !errors.Is(err, context.Canceled)) || (method != "interrupt" && err != nil) {
				t.Fatal(err)
			}
		})
	}
}
