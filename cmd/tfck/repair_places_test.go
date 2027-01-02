package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// JSON has repairs for the selected places only, as --fix has.
func TestRepairsOutsideThePlace(t *testing.T) {
	root := t.TempDir()
	for name, text := range map[string]string{
		"main.tf":         "locals { item = { name = 1 } }\noutput \"n\" { value = local.item.nmae }\n",
		"example/main.tf": "module \"m\" { source = \"../\" }\n",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for place, want := range map[string]bool{root: true, filepath.Join(root, "example"): false} {
		var out bytes.Buffer
		if code := run([]string{place, "--format", "json", "--offline"}, &out, t.Output()); code != 1 || !strings.Contains(out.String(), "nmae") && !strings.Contains(out.String(), "Unsupported attribute") {
			t.Fatal(code, out.String())
		}
		if got := strings.Contains(out.String(), `"fix":`); got != want {
			t.Errorf("%s: repair %v, want %v", filepath.Base(place), got, want)
		}
	}
}
