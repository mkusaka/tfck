package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestDiagnoseBase(t *testing.T) {
	const (
		web  = "resource \"terraform_data\" \"web\" {\n  input = \"web server\"\n}\n"
		call = "module \"app\" {\n  source = \"./app\"\n}\n"
		root = "terraform {\n  backend \"local\" {}\n}\n"
	)
	for _, tc := range []struct {
		name         string
		before, head map[string]string
		want         []string
	}{
		{"no change", map[string]string{"main.tf": web}, map[string]string{"main.tf": web}, nil},
		{"rename", map[string]string{"main.tf": web}, map[string]string{"main.tf": strings.Replace(web, "\"web\"", "\"www\"", 1)}, []string{"TFCK_UNMOVED:1"}},
		{"rename with moved", map[string]string{"main.tf": web}, map[string]string{"main.tf": strings.Replace(web, "\"web\"", "\"www\"", 1) + "moved {\n  from = terraform_data.web\n  to   = terraform_data.www\n}\n"}, nil},
		{"replacement by another object", map[string]string{"main.tf": web}, map[string]string{"main.tf": "resource \"terraform_data\" \"db\" {\n  input = 5\n}\n"}, nil},
		{"removal", map[string]string{"main.tf": web}, map[string]string{"main.tf": "locals {}\n"}, nil},
		{"count to for_each", map[string]string{"main.tf": strings.Replace(web, "{\n", "{\n  count = 2\n", 1)}, map[string]string{"main.tf": strings.Replace(web, "{\n", "{\n  for_each = toset([\"a\"])\n", 1)}, []string{"TFCK_UNMOVED:1"}},
		{"single to count", map[string]string{"main.tf": web}, map[string]string{"main.tf": strings.Replace(web, "{\n", "{\n  count = 2\n", 1)}, nil},
		{"into a module", map[string]string{"main.tf": web}, map[string]string{"main.tf": call, "app/main.tf": web}, []string{"app/TFCK_UNMOVED:1"}},
		{"into a module with moved", map[string]string{"main.tf": web}, map[string]string{"main.tf": call + "moved {\n  from = terraform_data.web\n  to   = module.app.terraform_data.web\n}\n", "app/main.tf": web}, nil},
		{"module call renamed", map[string]string{"main.tf": call, "app/main.tf": web + strings.Replace(web, "\"web\"", "\"two\"", 1)}, map[string]string{"main.tf": strings.Replace(call, "\"app\"", "\"api\"", 1), "app/main.tf": web + strings.Replace(web, "\"web\"", "\"two\"", 1)}, []string{"TFCK_UNMOVED:1"}},
		{"module replaced by a registry module", map[string]string{"main.tf": call, "app/main.tf": web}, map[string]string{"main.tf": "module \"app\" {\n  source = \"example/app/aws\"\n}\n"}, nil},
		{"new root", map[string]string{"README.md": "x"}, map[string]string{"main.tf": web}, nil},
		{"interface", map[string]string{"main.tf": "variable \"a\" { default = 1 }\nvariable \"b\" {}\nvariable \"c\" { type = string }\nvariable \"d\" { type = string }\noutput \"o\" { value = 1 }\n"},
			map[string]string{"main.tf": "variable \"a\" {}\nvariable \"c\" { type = list(string) }\nvariable \"d\" { type = any }\nvariable \"e\" {}\nvariable \"f\" { default = 1 }\n"},
			[]string{"TFCK_INTERFACE:1", "TFCK_INTERFACE:1", "TFCK_INTERFACE:1", "TFCK_INTERFACE:2", "TFCK_INTERFACE:4"}},
		{"interface of a root", map[string]string{"main.tf": root + "variable \"b\" {}\n"}, map[string]string{"main.tf": root}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			git := func(args ...string) {
				t.Helper()
				cmd := exec.Command("git", append([]string{"-c", "user.name=test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
				cmd.Dir = repo
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v: %s", args, err, out)
				}
			}
			dir := filepath.Join(repo, "envs", "prod")
			fill := func(files map[string]string) {
				t.Helper()
				if err := os.RemoveAll(dir); err != nil {
					t.Fatal(err)
				}
				for name, text := range files {
					path := filepath.Join(dir, name)
					if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			git("init", "-q", "-b", "main")
			fill(tc.before)
			git("add", "-A")
			git("commit", "-q", "-m", "base")
			fill(tc.head)
			var out, errOut bytes.Buffer
			if code := run([]string{"diagnose", dir, "--base", "main"}, &out, &errOut); code != 0 {
				t.Fatal(code, out.String(), errOut.String())
			}
			var got []string
			for _, m := range regexp.MustCompile("(?m)^(app/)?main.tf:(\\d+):\\d+ warning \\[(TFCK_(?:UNMOVED|INTERFACE))\\]").FindAllStringSubmatch(out.String(), -1) {
				got = append(got, m[1]+m[3]+":"+m[2])
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v\n%s", got, tc.want, out.String())
			}
		})
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"diagnose", t.TempDir(), "--base", "main"}, &out, &errOut); code != 2 {
		t.Fatal("a base outside a repository was accepted")
	}
}
