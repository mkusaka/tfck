package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/lsp"
)

type editorFrames chan []byte

func (out editorFrames) Write(frame []byte) (int, error) {
	out <- bytes.Clone(frame)
	return len(frame), nil
}

func TestEditorOutsideModule(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "envs", "prod")
	const main = `module "child" {
 source = "../../modules/child"
 value = 42
}`
	const child = `variable "value" { type = number }
output "broken" { value = var.missing }`
	const childFile = "../../modules/child/main.tf"
	fixFixture(t, root, map[string]string{"main.tf": main, childFile: child})
	uri := func(path string) string {
		path = filepath.ToSlash(path)
		if path[0] != '/' {
			path = "/" + path
		}
		return (&url.URL{Scheme: "file", Path: path}).String()
	}
	mainURI := uri(filepath.Join(root, "main.tf"))
	childURI := uri(filepath.Join(root, childFile))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	in, sendPipe := io.Pipe()
	out := make(editorFrames, 64)
	defer sendPipe.Close()
	done := make(chan error, 1)
	go func() {
		err := lsp.ServeContext(ctx, in, out, func(ctx context.Context, root string, files map[string][]byte) []lsp.Diagnostic {
			return editorDiagnostics(ctx, analysis.Options{}, root, files)
		})
		done <- err
	}()
	send := func(method string, id int, params obj) {
		t.Helper()
		msg := obj{"method": method, "params": params}
		if id != 0 {
			msg["id"] = id
		}
		b, _ := json.Marshal(msg)
		if _, err := fmt.Fprintf(sendPipe, "Content-Length: %d\r\n\r\n%s", len(b), b); err != nil {
			t.Fatal(err)
		}
	}
	await := func(wantURI, wantCode string, wantVersion int, relocated bool) {
		t.Helper()
		for {
			var frame []byte
			select {
			case frame = <-out:
			case <-ctx.Done():
				t.Fatalf("waiting for %q (version %d): %v", wantCode, wantVersion, ctx.Err())
			}
			_, b, _ := bytes.Cut(frame, []byte("\r\n\r\n"))
			var msg struct {
				Method string
				Params struct {
					URI         string
					Version     int
					Diagnostics []struct {
						Code string
						Data struct{ Relocated bool }
					}
				}
			}
			if err := json.Unmarshal(b, &msg); err != nil {
				t.Fatal(err)
			}
			p := msg.Params
			if msg.Method != "textDocument/publishDiagnostics" || p.URI != wantURI || p.Version != wantVersion {
				continue
			}
			if wantCode == "" && len(p.Diagnostics) == 0 {
				return
			}
			for _, d := range p.Diagnostics {
				if d.Code == wantCode && d.Data.Relocated == relocated {
					return
				}
			}
		}
	}
	folder := obj{"uri": uri(base), "name": "fixture"}
	send("initialize", 1, obj{"workspaceFolders": []obj{folder}})
	send("textDocument/didOpen", 0, obj{"textDocument": obj{"uri": mainURI, "version": 1, "text": main}})
	await(childURI, "TFCK_REFERENCE", 0, false)

	// Only the caller knows the variable is a number. The standalone child
	// pass must not overwrite the caller's diagnostic for the open buffer.
	const overlay = `variable "value" { type = any }
output "broken" { value = var.value.missing }`
	send("textDocument/didOpen", 0, obj{"textDocument": obj{"uri": childURI, "version": 1, "text": overlay}})
	await(childURI, "TFCK_EXPRESSION", 1, false)
	edit := func(version int, text string) {
		send("textDocument/didChange", 0, obj{"textDocument": obj{"uri": childURI, "version": version}, "contentChanges": []obj{{"text": text}}})
	}
	edit(2, `variable "value" { type = any }`)
	await(childURI, "", 2, false)
	edit(3, overlay)
	await(childURI, "TFCK_EXPRESSION", 3, false)
	send("textDocument/didClose", 0, obj{"textDocument": obj{"uri": childURI}})
	await(childURI, "TFCK_REFERENCE", 0, false)

	watch := func(text string) {
		fixFixture(t, root, map[string]string{childFile: text})
		send("workspace/didChangeWatchedFiles", 0, obj{"changes": []obj{{"uri": childURI, "type": 2}}})
	}
	watch(`variable "value" { type = number }`)
	await(childURI, "", 0, false)
	watch(child)
	await(childURI, "TFCK_REFERENCE", 0, false)

	send("workspace/didChangeWorkspaceFolders", 0, obj{"event": obj{"removed": []obj{folder}, "added": []obj{{"uri": uri(root), "name": "env"}}}})
	await(mainURI, "TFCK_REFERENCE", 1, true)
	await(childURI, "", 0, false)
	send("exit", 0, nil)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
