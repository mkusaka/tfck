//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestEditorProviderProcessLifecycle(t *testing.T) {
	fixture := os.Getenv("TFCK_TEST_FIXTURE")
	if fixture == "" {
		t.Skip("set TFCK_TEST_FIXTURE for the provider process test")
	}
	if os.Getenv("TFCK_TEST_EDITOR_CHILD") == "1" {
		os.Exit(runIn([]string{"lsp", "--mode", "concrete", "--provider-validation", "rpc", "--provider-bin", fixture}, os.Stdout, os.Stderr))
	}
	ps, err := exec.LookPath("ps")
	if err != nil {
		t.Skip("ps is required to identify the managed child")
	}
	testBin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"shutdown", "exit", "eof", "interrupt", "terminate"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, testBin, "-test.run=^TestEditorProviderProcessLifecycle$")
			cmd.Env = append(os.Environ(), "TFCK_TEST_EDITOR_CHILD=1")
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { cancel(); _ = cmd.Wait() }()
			write := func(method string, params obj, id int) {
				t.Helper()
				msg := obj{"jsonrpc": "2.0", "method": method, "params": params}
				if id != 0 {
					msg["id"] = id
				}
				b, _ := json.Marshal(msg)
				if _, err := fmt.Fprintf(in, "Content-Length: %d\r\n\r\n%s", len(b), b); err != nil {
					t.Fatal(err)
				}
			}
			assertNoMarkedValues := func(data []byte) {
				t.Helper()
				if bytes.Contains(data, []byte("sensitive-example")) || bytes.Contains(data, []byte("ephemeral-example")) {
					t.Fatal("marked configuration value reached the language server output")
				}
			}
			reader := bufio.NewReader(out)
			read := func(want string) []byte {
				t.Helper()
				header, err := reader.ReadString('\n')
				var size int
				if n, _ := fmt.Sscanf(header, "Content-Length: %d", &size); err != nil || n != 1 || size <= 0 || size > 1<<20 {
					t.Fatalf("expected an LSP message: %v", err)
				}
				if separator, err := reader.ReadString('\n'); err != nil || separator != "\r\n" {
					t.Fatal("invalid LSP frame separator")
				}
				data := make([]byte, size)
				if _, err := io.ReadFull(reader, data); err != nil {
					t.Fatal(err)
				}
				assertNoMarkedValues(data)
				if !bytes.Contains(data, []byte(want)) {
					t.Fatalf("missing %s in LSP response: %s", want, data)
				}
				return data
			}
			uri := (&url.URL{Scheme: "file", Path: filepath.Join(t.TempDir(), "main.tf")}).String()
			write("initialize", obj{}, 1)
			read(`"id":1`)
			write("initialized", obj{}, 0)
			const source = `variable "temporary" {
  type = string
  ephemeral = true
  default = "ephemeral-example"
}
resource "fixture_item" "sample" { label = sensitive("sensitive-example") }
resource "fixture_item" "temporary" { label = var.temporary }
`
			write("textDocument/didOpen", obj{"textDocument": obj{"uri": uri, "version": 1, "text": source}}, 0)
			read(`"code":"TFCK_SCHEMA"`)
			live := read(`"code":"TFCK-V010"`)
			if bytes.Count(live, []byte(`"code":"TFCK-V010"`)) != 2 || bytes.Contains(live, []byte(`"provider_message"`)) || bytes.Contains(live, []byte(`"actual"`)) {
				t.Fatal("both marked values should be rejected without value-bearing details")
			}
			rows, err := exec.CommandContext(ctx, ps, "-A", "-o", "pid=,ppid=").Output()
			if err != nil {
				t.Fatal(err)
			}
			var children []int
			for row := range strings.SplitSeq(string(rows), "\n") {
				var pid, parent int
				if n, _ := fmt.Sscan(row, &pid, &parent); n == 2 && parent == cmd.Process.Pid {
					children = append(children, pid)
				}
			}
			if len(children) != 1 {
				t.Fatalf("expected one running provider, got %d", len(children))
			}
			assertGone := func() {
				t.Helper()
				if err := syscall.Kill(children[0], 0); !errors.Is(err, syscall.ESRCH) {
					t.Fatalf("provider still running after %s: %v", mode, err)
				}
			}
			switch mode {
			case "shutdown":
				write("shutdown", obj{}, 2)
				read(`"result":null`)
				assertGone()
				write("exit", obj{}, 0)
			case "exit":
				write("exit", obj{}, 0)
			case "eof":
				in.Close()
			default:
				sig := os.Interrupt
				if mode == "terminate" {
					sig = syscall.SIGTERM
				}
				if err := cmd.Process.Signal(sig); err != nil {
					t.Fatal(err)
				}
			}
			trailing, err := io.ReadAll(reader)
			assertNoMarkedValues(trailing)
			if err != nil || len(trailing) != 0 {
				t.Fatalf("unexpected output after %s: %v", mode, err)
			}
			if err := cmd.Wait(); mode == "interrupt" || mode == "terminate" {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 2 {
					t.Fatalf("unexpected interrupted exit: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			assertGone()
			assertNoMarkedValues(stderr.Bytes())
		})
	}
}
