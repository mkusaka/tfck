package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInitReadsNoState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script in place of terraform")
	}
	bin, root := t.TempDir(), t.TempDir()
	script := `#!/bin/sh
printf '%s|' "$@" "$TF_DATA_DIR" "$TF_WORKSPACE" "$TF_CLI_ARGS_init" > "$RECORD"
mkdir -p "terraform.tfstate.d/$TF_WORKSPACE" "$TF_DATA_DIR/modules/label"
echo 'output "x" { value = local.missing }' > "$TF_DATA_DIR/modules/label/main.tf"
echo '{"Modules":[{"Key":"label","Source":"s3::https://example.com/label.zip","Dir":".terraform/tfck/modules/label"}]}' > "$TF_DATA_DIR/modules/modules.json"
test -z "$FAIL" || exit 1
echo '# created' > .terraform.lock.hcl
`
	for path, text := range map[string]string{
		filepath.Join(bin, "terraform"): script,
		filepath.Join(root, "main.tf"):  "module \"label\" { source = \"s3::https://example.com/label.zip\" }\n",
	} {
		if err := os.WriteFile(path, []byte(text), 0700); err != nil {
			t.Fatal(err)
		}
	}
	record := filepath.Join(bin, "record")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("RECORD", record)
	t.Setenv("TF_DATA_DIR", "elsewhere")
	t.Setenv("TF_WORKSPACE", "production")
	t.Setenv("TF_CLI_ARGS_init", "-backend=true")
	var out, stderr bytes.Buffer
	if exit := runIn([]string{"init", root}, &out, &stderr); exit != 0 || !strings.Contains(stderr.String(), "Commit it") {
		t.Fatal(exit, out.String(), stderr.String())
	}
	got, err := os.ReadFile(record)
	if want := "init|-backend=false|-input=false|-no-color|.terraform/tfck|tfck-no-state||"; err != nil || string(got) != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(root, "terraform.tfstate.d")); !os.IsNotExist(err) {
		t.Fatal("left the workspace directory behind")
	}
	out.Reset()
	if exit := runIn([]string{root}, &out, &stderr); exit != 1 || !strings.Contains(out.String(), ".terraform/tfck/modules/label/main.tf:1:") {
		t.Fatal(exit, out.String())
	}
	// Nothing is missing now, so this needs neither Terraform nor the network.
	if exit := runIn([]string{"init", root}, &out, &stderr); exit != 0 {
		t.Fatal(exit, stderr.String())
	}
	if err := os.RemoveAll(filepath.Join(root, ".terraform")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAIL", "1")
	if exit := runIn([]string{"init", root}, &out, &stderr); exit != 2 {
		t.Fatal(exit)
	}
	if err := os.RemoveAll(filepath.Join(root, ".terraform")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	stderr.Reset()
	if exit := runIn([]string{"init", root}, &out, &stderr); exit != 2 || !strings.Contains(stderr.String(), "needs the terraform command") {
		t.Fatal(exit, stderr.String())
	}
}
