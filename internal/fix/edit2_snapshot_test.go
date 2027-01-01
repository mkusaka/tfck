package fix

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/zclconf/go-cty/cty"
)

func TestSpanRejectsInvalidEndAtStartOfFile(t *testing.T) {
	p := positions([]byte("x = 1\n"))
	at := analysis.Location{Line: 1, Column: 1, EndLine: 1, EndColumn: 7}
	if _, ok := p.span(at); ok {
		t.Fatal("accepted an out-of-bounds end")
	}
}

func TestDiffSplitsDistantHunks(t *testing.T) {
	const src = "old\n" + "1\n2\n3\n4\n5\n6\n7\n8\n9\n" + "last\n"
	at := strings.Index(src, "last")
	r := Result{original: map[string][]byte{"main.tf": []byte(src)}, changes: map[string][]change{
		"main.tf": {{Span{0, 3}, "new\nadded"}, {Span{at, at + 4}, "end"}},
	}}
	var out strings.Builder
	if err := r.Diff(&out, func(s string) string { return s }); err != nil {
		t.Fatal(err)
	}
	const want = "--- a/main.tf\n+++ b/main.tf\n@@ -1,4 +1,5 @@\n-old\n+new\n+added\n 1\n 2\n 3\n@@ -8,4 +9,4 @@\n 7\n 8\n 9\n-last\n+end\n"
	if out.String() != want {
		t.Fatalf("diff:\n%s", &out)
	}
}

type beforeReplace struct {
	context.Context
	check func()
}

func (c beforeReplace) Err() error {
	c.check()
	return c.Context.Err()
}

func TestReplaceRefusesChangedIdentity(t *testing.T) {
	for _, mode := range []string{"missing", "permissions", "same bytes, new inode"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "main.tf")
			original := []byte("x = 1\n")
			if err := os.WriteFile(path, original, 0o600); err != nil {
				t.Fatal(err)
			}
			dir, err := os.OpenRoot(root)
			if err != nil {
				t.Fatal(err)
			}
			defer dir.Close()
			ctx := beforeReplace{t.Context(), func() {
				switch mode {
				case "missing":
					err = os.Remove(path)
				case "permissions":
					err = os.Chmod(path, 0o640)
				default:
					if err = os.Rename(path, filepath.Join(root, "old.tf")); err == nil {
						err = os.WriteFile(path, original, 0o600)
					}
				}
				if err != nil {
					t.Fatal(err)
				}
			}}
			if err := replaceFile(ctx, dir, "main.tf", original, []byte("x = 2\n")); err == nil {
				t.Error("overwrote an intervening filesystem change")
			}
			if entries, err := os.ReadDir(root); err != nil {
				t.Fatal(err)
			} else {
				for _, e := range entries {
					if strings.HasPrefix(e.Name(), ".tfck-fix-") {
						t.Error("temporary replacement was left behind")
					}
				}
			}
		})
	}
}

func TestPlanUsesOneDiskView(t *testing.T) {
	const src = "variable \"n\" { type = number }\nlocals { item = { name = 1 } }\noutput \"o\" { value = local.item.nmae }\n"
	t.Run("caller snapshot", func(t *testing.T) {
		opt := planFiles(t, map[string]string{"main.tf": src})
		var err error
		opt.Root, err = filepath.EvalSymlinks(opt.Root)
		if err != nil {
			t.Fatal(err)
		}
		opt.Disk = new(analysis.Disk)
		path := filepath.Join(opt.Root, "main.tf")
		if _, err := opt.Disk.ReadFile(path); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("locals {}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		plan, err := Plan(t.Context(), opt, false, Limit{}, io.Discard)
		if err != nil || len(plan.Edits) != 1 || plan.Edits[0].Replacement != "name" {
			t.Fatal(plan.Edits, err)
		}
		if err := plan.Write(t.Context(), opt.Root); err == nil {
			t.Fatal("wrote an edit against stale source")
		}
	})
	t.Run("inputs across verification", func(t *testing.T) {
		opt := planFiles(t, map[string]string{
			"main.tf":     src + "output \"payload\" { value = file(\"payload.txt\") }\n",
			"payload.txt": "content",
		})
		opt.Concrete = true
		plan, err := Plan(t.Context(), opt, false, Limit{Keep: func(analysis.Diagnostic) bool {
			if err := os.Remove(filepath.Join(opt.Root, "payload.txt")); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			return true
		}}, io.Discard)
		if err != nil || len(plan.Edits) != 1 || plan.Edits[0].Replacement != "name" {
			t.Fatal(plan.Edits, err)
		}
	})
}

func FuzzDiff(f *testing.F) {
	f.Add("a\n", "b\n", uint16(0), uint16(1))
	f.Add("a\r\n😀\nno newline", "insert\n", uint16(3), uint16(3))
	f.Add("", "insert", uint16(0), uint16(0))
	f.Fuzz(func(t *testing.T, src, replacement string, a, b uint16) {
		if len(src)+len(replacement) > 4096 {
			return
		}
		first, end := int(a)%(len(src)+1), int(b)%(len(src)+1)
		first, end = min(first, end), max(first, end)
		want := src[:first] + replacement + src[end:]
		r := Result{original: map[string][]byte{"main.tf": []byte(src)}, changes: map[string][]change{
			"main.tf": {{Span{first, end}, replacement}},
		}}
		var out strings.Builder
		if err := r.Diff(&out, func(s string) string { return s }); err != nil {
			t.Fatal(err)
		}
		if want == src && out.Len() == 0 {
			return
		}
		if got := applyDiff(t, src, out.String()); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
}

func FuzzNameTargets(f *testing.F) {
	f.Add("name", "renamed", byte(0))
	f.Add("éclair", "δ", byte(2))
	f.Add("a-b", "for", byte(3))
	f.Add("x", "new", byte(4))
	f.Fuzz(func(t *testing.T, old, next string, kind byte) {
		if len(old)+len(next) > 256 || !utf8.ValidString(old) || !utf8.ValidString(next) || !hclsyntax.ValidIdentifier(old) || !hclsyntax.ValidIdentifier(next) || old == next || cty.StringVal(old).AsString() != old {
			return
		}
		forms := []struct{ prefix, suffix, code string }{
			{"x = local.", ".value", "TFCK_REFERENCE"},
			{"x = local.obj[\"", "\"]", "TFCK_HIDDEN_ATTRIBUTE"},
			{"x = lookup(local.obj, \"", "\", null)", "TFCK_HIDDEN_ATTRIBUTE"},
			{"x = { \"", "\" = 1 }", "TFCK_EXTRA"},
			{"", " = 1", "TFCK_ARGUMENT"},
		}
		form := forms[int(kind)%len(forms)]
		prefix, suffix := form.prefix, form.suffix
		src := prefix + old + suffix + "\n"
		token := Span{len(prefix), len(prefix) + len(old)}
		site := token
		switch int(kind) % len(forms) {
		case 0:
			site = Span{4, len(src) - 1}
		case 1:
			site = Span{token.Start - 2, token.End + 2}
		case 2, 3:
			site = Span{token.Start - 1, token.End + 1}
		}
		reqs := []NameRequest{{site, form.code, next}, {site, form.code, "not an identifier"}}
		got := NameTargets(t.Context(), "main.tf", src, reqs)
		if len(got) != 2 || got[0] != token || got[1].Start < got[1].End {
			t.Fatalf("targets in %q: %v, want %v and no edit", src, got, token)
		}
		if out := patched(t, src, []change{{got[0], next}}); out != prefix+next+suffix+"\n" {
			t.Fatal(out)
		}
	})
}
