package lsp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"testing"
	"time"
)

func TestShutdownStopsNotifications(t *testing.T) {
	var in, out bytes.Buffer
	uri := fileURI(filepath.Join(t.TempDir(), "main.tf"))
	send := func(method string, p object, id int) {
		msg := object{"method": method, "params": p}
		if id > 0 {
			msg["id"] = id
		}
		b, _ := json.Marshal(msg)
		fmt.Fprintf(&in, "Content-Length: %d\r\n\r\n%s", len(b), b)
	}
	send("textDocument/didOpen", object{"textDocument": object{"uri": uri, "version": 1}}, 0)
	send("textDocument/didChange", object{"textDocument": object{"uri": uri, "version": 2}, "contentChanges": []change{{Text: "locals { n = 2 }"}}}, 0)
	send("shutdown", nil, 1)
	send("initialize", object{}, 2)
	send("exit", nil, 0)
	if err := Serve(&in, &out, nil); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(&out)
	shutdown, rejected := false, false
	for {
		b, err := readFrame(reader)
		if err == io.EOF {
			break
		}
		var msg object
		if err != nil || json.Unmarshal(b, &msg) != nil {
			t.Fatal("invalid response")
		}
		switch msg["id"] {
		case float64(1):
			shutdown = true
		case float64(2):
			rejected = shutdown && msg["error"] != nil
		default:
			if shutdown {
				t.Fatal("notification after shutdown")
			}

		}
	}
	if !shutdown || !rejected {
		t.Fatal("missing shutdown or invalid request response")
	}
}

func TestInterruptBlockedRead(t *testing.T) {
	r, w := io.Pipe()
	defer r.Close()
	defer w.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- ServeContext(ctx, r, io.Discard, nil) }()
	if _, err := io.WriteString(w, "Content-Length: 42\r\n\r\n{"); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("transport stayed blocked on a partial frame")
	}
}

func TestStopCancelsPendingAnalyzer(t *testing.T) {
	for _, method := range []string{"shutdown", "exit", "eof"} {
		t.Run(method, func(t *testing.T) {
			r, w := io.Pipe()
			defer r.Close()
			defer w.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			started := make(chan struct{})
			output := make(frameSink, 2)
			go func() {
				done <- ServeContext(ctx, r, output, func(ctx context.Context, _ string, _ map[string][]byte) []Diagnostic {
					close(started)
					<-ctx.Done()
					return []Diagnostic{{File: "main.tf", Message: "obsolete"}}
				})
			}()
			send := func(msg object) {
				t.Helper()
				b, _ := json.Marshal(msg)
				if _, err := fmt.Fprintf(w, "Content-Length: %d\r\n\r\n%s", len(b), b); err != nil {
					t.Fatal(err)
				}
			}
			uri := fileURI(filepath.Join(t.TempDir(), "main.tf"))
			send(object{"method": "textDocument/didOpen", "params": object{"textDocument": object{"uri": uri, "version": 1}}})
			<-started
			if method == "shutdown" {
				send(object{"method": "shutdown", "id": 1})
				select {
				case response := <-output:
					if !bytes.Contains([]byte(response), []byte(`"result":null`)) {
						t.Fatal("invalid shutdown response")
					}
				case <-time.After(3 * time.Second):
					t.Fatal("shutdown did not stop analyzer")
				}
			}
			if method == "eof" {
				w.Close()
			} else {
				send(object{"method": "exit"})
			}
			select {
			case err := <-done:
				if err != nil || len(output) > 0 {
					t.Fatal("unexpected transport exit")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("analyzer did not stop")
			}
		})
	}
}
