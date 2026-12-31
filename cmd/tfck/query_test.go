package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestQueryAndRename(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{
		"live/main.tf": "# The application.\nmodule \"app\" {\n  source = \"../modules/app\"\n  size   = 1\n}\n",
		"modules/app/main.tf": `variable "size" {
  description = "How many."
  type        = number
  default     = 1
}
variable "secret" {
  type      = string
  sensitive = true
  default   = "hidden_value"
}
resource "aws_security_group" "sg" {
  count = var.size
  dynamic "ingress" {
    for_each = [1]
    content { from_port = 22 }
  }
}
`,
	})
	call := func(exit int, args ...string) string {
		t.Helper()
		var out, errOut bytes.Buffer
		if got := run(args, &out, &errOut); got != exit {
			t.Fatalf("%v: exit %d, want %d: %s%s", args, got, exit, out.String(), errOut.String())
		}
		return out.String() + errOut.String()
	}
	if got, want := call(0, "query", "variable#size", root, "--refs"), `modules/app/main.tf:1:11 var.size
  docs: How many.
  type: number
  default: 1
  references: 
    live/main.tf:4:3
    modules/app/main.tf:12:15
`; got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	var found []map[string]any
	if err := json.Unmarshal([]byte(call(0, "query", "--format", "json", "module", root)), &found); err != nil || len(found) != 1 || found[0]["file"] != "live/main.tf" || found[0]["line"] != 2.0 || found[0]["docs"] != "The application." {
		t.Error(found, err)
	}
	if got := call(0, "query", "aws_security_group > ingress[from_port=22]", root); !strings.HasPrefix(got, "modules/app/main.tf:13:3 aws_security_group.sg.ingress") {
		t.Error(got)
	}
	if strings.Contains(call(0, "query", "variable", root), "hidden_value") {
		t.Error("printed a sensitive default")
	}
	if got := call(0, "query", "*:unused", root); !strings.Contains(got, "var.secret") || strings.Contains(got, "var.size") {
		t.Error(got)
	}
	for position, want := range map[string]string{
		"modules/app/main.tf:12:16": "modules/app/main.tf:1:11 var.size", // a reference
		"modules/app/main.tf:12:11": "modules/app/main.tf:1:11 var.size",
		"live/main.tf:4":            "modules/app/main.tf:1:11 var.size", // an argument of the call
		"modules/app/main.tf:15":    "modules/app/main.tf:15:5 aws_security_group.sg.ingress.content",
		"modules/app/main.tf:3":     "modules/app/main.tf:1:11 var.size",
	} {
		if got := call(0, "query", filepath.Join(root, position), root); !strings.HasPrefix(got, want+"\n") {
			t.Errorf("%s: %s", position, got)
		}
	}
	call(1, "query", filepath.Join(root, "live/main.tf:99"), root)
	call(1, "query", "output", root)
	call(2, "query", "output[", root)
	call(2, "rename", "variable", "x", root)
	call(2, "rename", "#size", "secret", root)
	call(1, "rename", "#size", "replicas", root)
	call(0, "rename", "#size", "replicas", root, "--write")
	call(0, "rename", "aws_security_group", "main", root, "--write")
	call(0, "move", filepath.Join(root, "modules/app"), filepath.Join(root, "modules/web/site"), root, "--write")
	for name, want := range map[string]string{
		"live/main.tf":             "source = \"../modules/web/site\"\n  replicas   = 1",
		"modules/web/site/main.tf": "count = var.replicas",
	} {
		b, err := os.ReadFile(filepath.Join(root, name))
		if err != nil || !strings.Contains(string(b), want) {
			t.Errorf("%s: %s %v", name, b, err)
		}
	}
	b, _ := os.ReadFile(filepath.Join(root, "modules/web/site/main.tf"))
	if !strings.HasSuffix(string(b), "moved {\n  from = aws_security_group.sg\n  to   = aws_security_group.main\n}\n") {
		t.Errorf("%s", b)
	}
	call(2, "move", filepath.Join(root, "missing"), filepath.Join(root, "x"), root)
}
