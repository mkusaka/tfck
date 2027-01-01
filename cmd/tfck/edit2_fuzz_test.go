package main

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/lsp"
)

func FuzzPlaceGlob(f *testing.F) {
	f.Add("*.tf", "main.tf", false)
	f.Add("[ab]??", "ax9", true)
	f.Add("[]", "a", false)
	f.Fuzz(func(t *testing.T, pattern, name string, absolute bool) {
		if len(pattern)+len(name) > 256 {
			return
		}
		cwd := string(filepath.Separator) + "repo"
		text := pattern
		if absolute {
			text = cwd + "/" + pattern
		}
		re, err := globPattern(cwd, text)
		if err == nil && re == nil {
			t.Fatal("successful parse returned no pattern")
		}
		// path.Match is an independent oracle for their common single-segment subset.
		if pattern == "" || pattern == "**" || name == "" || strings.ContainsAny(pattern, "\\/{},!^") || strings.ContainsAny(name, "/\\\n") || !utf8.ValidString(pattern) || !utf8.ValidString(name) {
			return
		}
		want, matchErr := path.Match(pattern, name)
		if matchErr != nil || strings.ContainsAny(pattern, "[-") {
			return // Character class syntax differs between path.Match and regexp.
		}
		if err != nil || re.MatchString(cwd+"/"+name) != want || re.MatchString(cwd+"/"+name+"/next.tf") != want || re.MatchString(cwd+"-other/"+name) {
			t.Fatalf("%q matching %q: want %v, pattern %v, error %v", text, name, want, re, err)
		}
	})
}

func FuzzRequestFlags(f *testing.F) {
	f.Add("json", "typed input", "--level\x00info")
	f.Add("sarif", "local.n", "--base\x00HEAD")
	f.Add("", "var.m", "--unknown")
	f.Fuzz(func(t *testing.T, format, expr, raw string) {
		if len(format)+len(expr)+len(raw) > 512 {
			return
		}
		if r, err := parseRequest(strings.Split(raw, "\x00")); err == nil {
			if r == nil || r.complete && r.action != "" || r.unsafe && r.action != "fix" || r.dryRun && r.action == "" {
				t.Fatal("inconsistent request", r)
			}
		}
		if !strings.HasPrefix(expr, "-") && expr != "" {
			for _, args := range [][]string{{expr, "--root=example", "--format=" + format}, {"--format=" + format, expr, "--root=example"}} {
				s, root, operand, err := parseInspection(args)
				if format != "json" && format != "text" {
					if err == nil {
						t.Fatal("inspection accepted unsupported format", format)
					}
				} else if err != nil || operand != expr || s.format != format || root != "example" {
					t.Fatal(args, s.format, root, operand, err)
				}
			}
		}
	})
}

func FuzzArchiveConfiguration(f *testing.F) {
	f.Add("main.tf", []byte("locals {}\n"), false)
	f.Add("note.txt", []byte("plain text"), false)
	f.Add("ignored", []byte("not a tar"), true)
	f.Fuzz(func(t *testing.T, leaf string, data []byte, raw bool) {
		if len(leaf) > 80 || len(data) > 4096 || !utf8.ValidString(leaf) || strings.ContainsAny(leaf, "/\\\x00:") || !filepath.IsLocal(leaf) || leaf == "." {
			return
		}
		root := t.TempDir()
		if raw {
			_ = extractConfiguration(bytes.NewReader(data), root)
			return
		}
		var buf bytes.Buffer
		w := tar.NewWriter(&buf)
		if err := w.WriteHeader(&tar.Header{Name: leaf, Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(data))}); err != nil {
			return
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if err := extractConfiguration(&buf, root); err != nil {
			t.Fatal(err)
		}
		want := leaf == ".terraform.lock.hcl" || strings.HasSuffix(leaf, ".tfvars") || strings.HasSuffix(leaf, ".tfvars.json") ||
			!strings.HasPrefix(leaf, ".") && (strings.HasSuffix(leaf, ".tf") || strings.HasSuffix(leaf, ".tf.json"))
		got, err := os.ReadFile(filepath.Join(root, leaf))
		if want && (err != nil || !bytes.Equal(got, data)) || !want && !os.IsNotExist(err) {
			t.Fatalf("%q retained=%v, want %v (error=%v)", leaf, err == nil, want, err)
		}
	})
}

func FuzzWaiverFile(f *testing.F) {
	f.Add("0123456789abcdef01234567", "reviewed", false)
	f.Add("short", "   ", false)
	f.Add(`{"bad":true}`, "", true)
	f.Fuzz(func(t *testing.T, id, reason string, raw bool) {
		if len(id)+len(reason) > 4096 || !utf8.ValidString(id) || !utf8.ValidString(reason) {
			return
		}
		data := []byte(id)
		if !raw {
			var err error
			data, err = json.Marshal(map[string]string{id: reason})
			if err != nil {
				t.Fatal(err)
			}
		}
		name := filepath.Join(t.TempDir(), "waivers.json")
		if err := os.WriteFile(name, data, 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := readWaivers(name)
		if !raw {
			wantOK := len(id) == 24 && strings.TrimSpace(reason) != ""
			if (err == nil) != wantOK || wantOK && (len(got) != 1 || got[id] != reason) {
				t.Fatal(got, err, wantOK)
			}
		}
		if err == nil {
			for id, why := range got {
				if len(id) != 24 || strings.TrimSpace(why) == "" {
					t.Fatal("accepted a malformed waiver", got)
				}
			}
		}
	})
}

func FuzzModuleSources(f *testing.F) {
	f.Add("./child", false)
	f.Add("../sibling", false)
	f.Add("example/network/test", false)
	f.Add(`{"module":`, true)
	f.Fuzz(func(t *testing.T, source string, raw bool) {
		if len(source) > 2048 || !utf8.ValidString(source) || strings.ContainsAny(source, "\x00\r\n\\") || strings.Contains(source, "${") || strings.Contains(source, "%{") {
			return
		}
		root := t.TempDir()
		data := []byte(source)
		if !raw {
			encoded, err := json.Marshal(source)
			if err != nil {
				t.Fatal(err)
			}
			data = []byte(`{"module":{"one":{"source":` + string(encoded) + `}}}`)
		}
		if err := os.WriteFile(filepath.Join(root, "main.tf.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := readConfigDir(root, new(analysis.Disk))
		if err != nil || got == nil || len(got.files) != 1 {
			t.Fatal(got, err)
		}
		if !raw {
			local := strings.HasPrefix(source, "./") || strings.HasPrefix(source, "../")
			if local && (len(got.calls) != 1 || got.calls[0] != filepath.Join(root, filepath.FromSlash(source))) || !local && len(got.calls) != 0 {
				t.Fatal(source, got.calls)
			}
		}
	})
}

func FuzzPrintChanges(f *testing.F) {
	f.Add("old", "new")
	f.Add("", "add")
	f.Add("remove", "")
	f.Fuzz(func(t *testing.T, old, next string) {
		if len(old)+len(next) > 1024 || old == next || strings.ContainsAny(old+next, "\r\n") {
			return
		}
		var out strings.Builder
		loc := lsp.Place{File: "main.tf", Line: 1, Column: 1}
		if err := printChanges(&out, lsp.Changes{Edits: []lsp.Edit{{Place: loc, Old: old, New: next}}}); err != nil {
			t.Fatal(err)
		}
		want := old + " -> " + next
		if old == "" {
			want = "add\n" + next
		} else if next == "" {
			want = "delete\n" + old
		}
		if out.String() != "main.tf:1:1 "+want+"\n" {
			t.Fatalf("got %q, want %q", &out, want)
		}
	})
}
