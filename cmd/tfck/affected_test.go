package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/analysis"
)

func TestAffectedRoots(t *testing.T) {
	repo := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		path := filepath.Join(repo, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	for name, text := range map[string]string{
		"envs/prod/main.tf":           "module \"app\" { source = \"../../modules/app\" }\n",
		"envs/dev/main.tf.json":       `{"module":{"net":{"source":"../../modules/net"}}}`,
		"envs/other/main.tf":          "locals { policy = file(\"../../shared/policy.json\") }\n",
		"modules/app/main.tf":         "module \"net\" { source = \"../net\" }\n",
		"modules/app/templates/x.tpl": "x",
		"modules/net/main.tf":         "locals {}\n",
		"shared/policy.json":          "{}",
		"README.md":                   "x",
	} {
		write(name, text)
	}
	git("init", "-q", "-b", "main")
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	git("tag", "start")
	for _, tc := range []struct {
		name, want string
		change     func()
	}{
		{"nothing", "", func() {}},
		{"unrelated file", "", func() { write("README.md", "y") }},
		{"one root", "envs/prod", func() { write("envs/prod/variables.tf", "") }},
		{"module used directly and through another", "envs/dev envs/prod", func() { write("modules/net/main.tf", "locals { a = 1 }\n") }},
		{"template below a module", "envs/prod", func() { write("modules/app/templates/x.tpl", "y") }},
		{"file outside every module", "envs/other", func() { write("shared/policy.json", "[]") }},
		{"deleted module", "envs/dev envs/prod", func() {
			if err := os.RemoveAll(filepath.Join(repo, "modules/net")); err != nil {
				t.Fatal(err)
			}
		}},
		{"rules file", "envs/dev envs/other envs/prod", func() { write("envs/.tfck.hcl", "rules {}\n") }},
		{"committed change", "envs/dev", func() {
			write("envs/dev/extra.tf", "")
			git("add", "-A")
			git("commit", "-q", "-m", "change")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.change()
			defer func() {
				git("reset", "-q", "--hard", "start")
				git("clean", "-qfd")
			}()
			var out, stderr bytes.Buffer
			if exit := runIn([]string{"affected", repo, "--base", "start"}, &out, &stderr); exit != 0 {
				t.Fatal(exit, stderr.String())
			}
			if got := strings.Join(strings.Fields(out.String()), " "); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
	var out, stderr bytes.Buffer
	if exit := runIn([]string{"affected", repo, "--base=--output=leak"}, &out, &stderr); exit != 2 {
		t.Fatal(exit, out.String())
	}
	if _, err := os.Stat(filepath.Join(repo, "leak")); err == nil {
		t.Fatal("a base revision was read as a git option")
	}
}

func TestGitHubFormat(t *testing.T) {
	t.Chdir(t.TempDir())
	root := filepath.Join("envs", "a,b")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	source := `variable "n" { type = number }
output "a" { value = var.n == "5%" }
resource "terraform_data" "x" { count = var.n }
output "b" { value = var.m }
`
	if err := os.WriteFile(filepath.Join(root, "main.tf"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	exit := run([]string{root, "--format", "github"}, &out, &stderr)
	want := `::warning file=envs/a%2Cb/main.tf,line=2,endLine=2,col=22,endColumn=35,title=TFCK_COMPARE::The operands have different types, so this comparison is always false%0Aexpected: number%0Aactual: string
::error file=envs/a%2Cb/main.tf,line=4,endLine=4,col=22,endColumn=27,title=TFCK_REFERENCE::Undeclared reference var.m%0Asuggestion: n
`
	if exit != 1 || !strings.HasPrefix(out.String(), want) || !strings.HasSuffix(out.String(), "\n1 errors, 1 deferred, 0 suppressed\n") {
		t.Fatalf("exit %d\n%s%s", exit, out.String(), stderr.String())
	}
}

func TestAffectedBoundaries(t *testing.T) {
	// The repository itself may be a hidden directory.
	repo := filepath.Join(t.TempDir(), ".repo")
	call := func(source string) string { return "module \"m\" { source = " + source + " }\n" }
	fixFixture(t, repo, map[string]string{
		"a/main.tf":                "locals {}\n",
		"a/b/main.tf":              "locals {}\n",
		"a/b/script.sh":            "",
		"root/main.tf":             call(`"../a/b"`) + call("var.source") + call("null") + call("1") + call(`"hashicorp/x/aws"`) + "module \"n\" {}\n",
		"node_modules/pkg/main.tf": "locals {}\n",
		".cache/c/main.tf":         "locals {}\n",
		"other/d.tf/keep.txt":      "",
		"other/main.tf":            "locals {}\n",
	})
	dirs, err := configDirs(repo, new(analysis.Disk))
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for dir := range dirs {
		name, _ := filepath.Rel(repo, dir)
		found = append(found, filepath.ToSlash(name))
	}
	slices.Sort(found)
	if want := []string{"a", "a/b", "other", "root"}; !slices.Equal(found, want) {
		t.Fatal(found)
	}
	// A file belongs to the closest directory with configuration only.
	dirty := map[string]bool{}
	markDirty(dirs, dirty, repo, filepath.Join(repo, "a", "b", "script.sh"))
	affected := affectedDirs(dirs, dirty)
	for name, want := range map[string]bool{"a": false, "a/b": true, "root": true, "other": false} {
		if got := affected[filepath.Join(repo, filepath.FromSlash(name))]; got != want {
			t.Error(name, got)
		}
	}
}
