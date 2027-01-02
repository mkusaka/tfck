package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mkusaka/tfck/internal/provider"
)

// A result may only be used again if a new analysis would be the same, so each
// kind of input has to make it stale.
func TestKeptResults(t *testing.T) {
	root, cache := t.TempDir(), t.TempDir()
	t.Setenv("TFCK_CACHE_DIR", cache)
	fixFixture(t, root, map[string]string{
		".git/HEAD": "",
		"main.tf": `
module "child" { source = "./child" }
module "other" { source = "./linked" }
module "installed" {
  source  = "example/name/test"
  version = "1.0.0"
}
locals {
  tried = try(1, 2)
  typo  = lenght("a")
  text  = file("${path.module}/data/text")
  size  = local.text == "a" ? 1 : [][0]
  files = { for f in fileset(path.module, "data/*.json") : f => 1 }
  one   = local.files["data/a.json"]
  there = fileexists("${path.module}/flag") ? [][0] : 1
}
output "all" { value = [local.size, local.one, local.there, module.child.x, module.other.x, module.installed.x] }
`,
		"data/text": "a", "data/a.json": "{}",
		"child/main.tf":                   `output "x" { value = 1 }`,
		"first/main.tf":                   `output "x" { value = 1 }`,
		"second/main.tf":                  `output "y" { value = 1 }`,
		".terraform/modules/modules.json": `{"Modules":[{"Key":"installed","Dir":".terraform/modules/one","Source":"registry.terraform.io/example/name/test","Version":"1.0.0"}]}`,
		".terraform/modules/one/main.tf":  `output "x" { value = 1 }`,
		".terraform/modules/two/main.tf":  `output "y" { value = 1 }`,
	})
	link := func(to string) {
		t.Helper()
		_ = os.Remove(filepath.Join(root, "linked"))
		if err := os.Symlink(to, filepath.Join(root, "linked")); err != nil {
			t.Skip("no symbolic links")
		}
	}
	link("first")
	check := func(args ...string) string {
		t.Helper()
		var out, stderr strings.Builder
		if exit := run(append([]string{root, "--format", "json"}, args...), &out, &stderr); exit == 2 {
			t.Fatal(stderr.String())
		}
		return out.String()
	}
	// The time of the files tells whether a run has written them again.
	old := time.Now().Add(-time.Hour)
	age := func() {
		t.Helper()
		paths, _ := filepath.Glob(filepath.Join(provider.ResultsDir(), "*.gob"))
		if len(paths) == 0 {
			t.Fatal("nothing was kept")
		}
		for _, path := range paths {
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	written := func() bool {
		paths, _ := filepath.Glob(filepath.Join(provider.ResultsDir(), "*.gob"))
		for _, path := range paths {
			if info, err := os.Stat(path); err != nil || time.Since(info.ModTime()) < 30*time.Minute {
				return true
			}
		}
		return false
	}
	put := func(name, text string) func() {
		return func() { fixFixture(t, root, map[string]string{name: text}) }
	}
	original := check()
	for _, tc := range []struct {
		name   string
		change func()
	}{
		{"a file of the root", put("more.tf", `locals { a = missing.b }`)},
		{"a child module", put("child/main.tf", `output "y" { value = 1 }`)},
		{"a link to a module", func() { link("second") }},
		{"the installed modules", put(".terraform/modules/modules.json", `{"Modules":[{"Key":"installed","Dir":".terraform/modules/two","Source":"registry.terraform.io/example/name/test","Version":"1.0.0"}]}`)},
		{"what file reads", put("data/text", "b")},
		{"what fileset finds", func() {
			if err := os.Remove(filepath.Join(root, "data/a.json")); err != nil {
				t.Fatal(err)
			}
		}},
		{"what fileexists finds", put("flag", "")},
		{"a variable file", put("prod.tfvars", "missing = [")},
		{"the rules", put(".tfck.hcl", `rules { TFCK_MODULE = "off" }`)},
		{"the lockfile", put(".terraform.lock.hcl", `provider "registry.terraform.io/hashicorp/aws" { version = "1.0.0" }`)},
		{"a schema", func() { fixFixture(t, cache, map[string]string{"replacements/new.json": "{}"}) }},
	} {
		age()
		if before := check(); before != original || written() {
			t.Fatalf("before %s: an unchanged root was checked again: %t\n%s\n%s", tc.name, written(), before, original)
		}
		tc.change()
		got := check()
		if !written() {
			t.Errorf("%s has changed, but the old result was used", tc.name)
		}
		if want := check("--no-cache"); got != want {
			t.Errorf("%s: got %s\nwant %s", tc.name, got, want)
		}
		original = check()
	}
	age()
	if check("--no-cache"); !written() {
		t.Error("--no-cache did not replace the result")
	}
	if exit := run([]string{"cache", "clean"}, &strings.Builder{}, &strings.Builder{}); exit != 0 {
		t.Fatal(exit)
	}
	if _, err := os.Stat(provider.ResultsDir()); !os.IsNotExist(err) {
		t.Fatal("results are left: ", err)
	}
}
