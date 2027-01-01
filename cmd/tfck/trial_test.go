package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// Agents often run the command from another directory with an absolute path.
func TestPlaceFarAway(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fixFixture(t, parent, map[string]string{
		"repo/.git/HEAD":       "",
		"repo/env/main.tf":     "module \"m\" {\n  source = \"../mod\"\n  n = []\n}\n",
		"repo/mod/main.tf":     "variable \"n\" {\n  type = number\n}\n",
		"other/broken/main.tf": "locals {",
		"a/b/c/d/e/f/g/x.txt":  "",
	})
	t.Chdir(filepath.Join(parent, "a"))
	a, err := newArea([]string{filepath.Join(parent, "repo", "mod")}, "")
	if err != nil || a.top != filepath.Join(parent, "repo") {
		t.Fatal("the repository of the place decides where callers are looked for", a, err)
	}
	var out, errOut bytes.Buffer
	if exit := run([]string{"../repo"}, &out, &errOut); exit != 1 || !strings.Contains(out.String(), "../repo/env/main.tf:3:7 error [TFCK_TYPE]") || strings.Contains(out.String(), "broken") {
		t.Fatal(exit, out.String(), errOut.String())
	}
	far := "/" + strings.Repeat("x/", 40) + "cwd"
	if got := (&area{cwd: far}).display("/r/main.tf"); got != "/r/main.tf" {
		t.Error(got)
	}
}

func TestRepairInJSON(t *testing.T) {
	root := t.TempDir()
	schema := filepath.Join(root, "schema.json")
	fixFixture(t, root, map[string]string{
		"schema.json": `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/example":{"provider":{"block":{}},"resource_schemas":{"example_item":{"block":{"attributes":{"name":{"type":"string","optional":true}}}}}}}}`,
		"main.tf":     "resource \"example_item\" \"a\" {\n  nmae = \"x\"\n}\n",
	})
	var out, errOut bytes.Buffer
	run([]string{root, "--schema", schema, "--format", "json"}, &out, &errOut)
	var report struct {
		Diagnostics []struct {
			Code string
			Fix  *struct {
				Safety string
				Edits  []struct{ Replacement string }
			}
		}
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || len(report.Diagnostics) != 1 {
		t.Fatal(err, out.String(), errOut.String())
	}
	// The same holds for a module that is only reached through its caller.
	fixFixture(t, root, map[string]string{"schema.json": "", "main.tf": "module \"m\" {\n  source = \"./m\"\n}\n", "m/main.tf": "variable \"size\" {\n  type = string\n}\nlocals {\n  a = var.siez\n}\n"})
	out.Reset()
	run([]string{root, "--format", "json"}, &out, &errOut)
	if !strings.Contains(out.String(), `"fix":{"safety":"safe","edits":[{"range":{"file":`) || !strings.Contains(out.String(), `"replacement":"size"`) {
		t.Error(out.String())
	}
	if fix := report.Diagnostics[0].Fix; fix == nil || fix.Safety != "safe" || len(fix.Edits) != 1 || fix.Edits[0].Replacement != "name" {
		t.Fatalf("%+v", report)
	}
}
