package main

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mkusaka/tfck/internal/analysis"
)

func edit2Tool(t *testing.T, name, script string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestAffectedScopeAndOutput(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fixFixture(t, root, map[string]string{"one/main.tf": "locals {} # " + filepath.Base(root) + "\n", "two/main.tf": "locals {}\n"})
	edit2Tool(t, "git", `case "$1" in
rev-parse) printf '%s\n' "$EDIT2_REPO";;
diff) if [ "$EDIT2_EMPTY" != yes ]; then printf 'one/main.tf\000two/main.tf\000'; fi;;
ls-files) :;;
*) exit 1;;
esac`)
	t.Setenv("EDIT2_REPO", root)
	t.Setenv("EDIT2_EMPTY", "no")
	t.Chdir(filepath.Join(root, "one"))
	var out, stderr strings.Builder
	args := []string{"--base", "HEAD", "--format", "json"}
	if exit := affected(args, &out, &stderr); exit != 0 || out.String() != "[\".\"]\n" || stderr.Len() != 0 {
		t.Fatal(exit, &out, &stderr)
	}
	for _, arg := range [][]string{args, {root, "--base", "HEAD"}} {
		var broken edit2FailFirst
		stderr.Reset()
		if exit := affected(arg, &broken, &stderr); exit != 2 || broken != 1 || stderr.String() != "Cannot print affected roots\n" {
			t.Fatal(arg, exit, broken, &stderr)
		}
	}
	stderr.Reset()
	if exit := affected([]string{"--base", "HEAD", "--format", "unknown"}, io.Discard, &stderr); exit != 2 || !strings.HasPrefix(stderr.String(), "Usage:") {
		t.Fatal(exit, &stderr)
	}
	t.Setenv("EDIT2_EMPTY", "yes")
	out.Reset()
	stderr.Reset()
	if exit := affected(args, &out, &stderr); exit != 0 || out.String() != "[]\n" || stderr.Len() != 0 {
		t.Fatal(exit, &out, &stderr)
	}
}

func TestPlacesNormalizePathsAndKeepClosestModule(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fixFixture(t, root, map[string]string{"main.tf": "locals {}\n", "nested/main.tf": "locals {}\n", "nested/tests/input.tfvars": ""})
	t.Chdir(root)
	var normalized string
	for _, text := range []string{root + "/nested/../main.tf", "nested/tests/input.tfvars", "nested/m[a]in.tf"} {
		a, err := newArea([]string{text}, "")
		if err != nil {
			t.Fatal(text, err)
		}
		want := root
		if !filepath.IsAbs(text) {
			want = filepath.Join(root, "nested")
		} else {
			normalized = a.places[0].path
		}
		if got := a.modules(); !slices.Equal(got, []string{want}) {
			t.Fatal(text, got)
		}
	}
	if normalized != filepath.Join(root, "main.tf") {
		t.Fatal("place did not normalize dot segments", normalized)
	}
	if got := (&area{cwd: filepath.FromSlash("/a/x")}).display(filepath.FromSlash("/a/y")); got != "../y" {
		t.Fatal("relative path should win ties", got)
	}
}

func TestAffectedConfigurationBoundaries(t *testing.T) {
	parent := t.TempDir()
	repo := filepath.Join(parent, "repo")
	inside, outside := filepath.Join(repo, "one"), filepath.Join(parent, "other")
	dirs := map[string]*configDir{parent: {}, inside: {}, outside: {}}
	for _, tc := range []struct {
		path string
		want bool
	}{
		{filepath.Join(repo, ".tfck.hcl"), true},
		{filepath.Join(repo, "orphan", "template.txt"), false},
	} {
		dirty := map[string]bool{}
		markDirty(dirs, dirty, repo, tc.path)
		if dirty[parent] || dirty[outside] || dirty[inside] != tc.want {
			t.Fatal(tc.path, dirty)
		}
	}
	fixFixture(t, repo, map[string]string{
		"invalid.tf.json": `{"module":`,
		"irrelevant.tf":   `locals { text = "./ignored" }`,
		"main.tf": `module "one" { source = "./one" }
module "unknown" { source = "prefix/${var.source}" }
module "null" { source = true ? null : "./not-selected" }
`,
		"other.tf.json": `{"module":{"two":{"source":"./two"},"bad":{"source":"${var.source}"}}}`,
	})
	got, err := readConfigDir(repo, new(analysis.Disk))
	if err != nil || got == nil || !slices.Equal(got.calls, []string{inside, filepath.Join(repo, "two")}) || len(got.files) != 4 {
		t.Fatal(got, err)
	}
}

func TestBaseArchiveProcessAndInitSource(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var payload bytes.Buffer
	tarball := tar.NewWriter(&payload)
	const older = `provider "registry.example/test/fixture" { version = "1.0.0" }`
	if err := tarball.WriteHeader(&tar.Header{Name: ".terraform.lock.hcl", Mode: 0o600, Size: int64(len(older))}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(tarball, older); err != nil {
		t.Fatal(err)
	}
	if err := tarball.Close(); err != nil {
		t.Fatal(err)
	}
	// A tar reader stops at the end marker, before all the producer's bytes.
	payload.Write(bytes.Repeat([]byte{0}, 2<<20))
	archive := filepath.Join(t.TempDir(), "archive")
	if err := os.WriteFile(archive, payload.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	edit2Tool(t, "git", `case "$1" in
rev-parse) printf '%s\n' "$EDIT2_REPO";;
merge-base) [ "$3" != invalid ] && printf 'base\n';;
archive)
  if [ "$EDIT2_ARCHIVE" = invalid ]; then
    printf '%0512d' 0
  else
    cat "$EDIT2_TAR"
  fi
  [ "$EDIT2_ARCHIVE" != failed ];;
*) exit 1;;
esac`)
	t.Setenv("EDIT2_REPO", root)
	t.Setenv("EDIT2_TAR", archive)
	for _, mode := range []string{"valid", "invalid", "failed"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("EDIT2_ARCHIVE", mode)
			ctx, cancel := context.WithTimeout(t.Context(), 750*time.Millisecond)
			defer cancel()
			dir, cleanup, err := baseRoot(ctx, root, "HEAD")
			defer cleanup()
			if (err == nil) != (mode == "valid") {
				t.Fatal(dir, err)
			}
		})
	}
	t.Setenv("EDIT2_ARCHIVE", "valid")
	edit2Tool(t, "terraform", `exit 0`)
	fixFixture(t, root, map[string]string{".terraform.lock.hcl": "# no installed providers\n"})
	for _, tc := range []struct {
		args []string
		exit int
		want string
	}{
		{[]string{root, "--base", "HEAD"}, 2, "--base needs --provider-source"},
		{[]string{root, "--provider-source", "--base", "invalid"}, 2, "cannot read the base revision"},
		{[]string{root, "--provider-source", "--base", "HEAD"}, 0, "registry.example/test/fixture 1.0.0"},
		{[]string{root, "--provider-source"}, 0, ""},
		{[]string{""}, 2, "give one directory"},
	} {
		var stderr strings.Builder
		if got := prepare(tc.args, io.Discard, &stderr, true); got != tc.exit || !strings.Contains(stderr.String(), tc.want) || strings.Contains(stderr.String(), "Add --provider-source") {
			t.Error(tc.args, got, &stderr)
		}
	}
	var hint strings.Builder
	if exit := install([]string{root}, io.Discard, &hint); exit != 0 || !strings.Contains(hint.String(), "Add --provider-source") {
		t.Fatal(exit, &hint)
	}
	if exit := cacheSchemas([]string{root}, io.Discard, edit2UnexpectedWrite{t}); exit != 0 {
		t.Fatal(exit)
	}
	fixFixture(t, root, map[string]string{".terraform.lock.hcl": older})
	var stderr strings.Builder
	if exit := cacheSchemas([]string{root}, io.Discard, &stderr); exit != 2 || !strings.Contains(stderr.String(), "registry.example/test/fixture") {
		t.Fatal(exit, &stderr)
	}
}

type edit2UnexpectedWrite struct{ t *testing.T }

func (w edit2UnexpectedWrite) Write(p []byte) (int, error) {
	w.t.Errorf("unexpected output %q", p)
	return len(p), nil
}
