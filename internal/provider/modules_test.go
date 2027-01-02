package provider

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitSource(t *testing.T) {
	for source, want := range map[string]string{
		"github.com/corp/net":                                      "https://github.com/corp/net.git||",
		"github.com/corp/net.git//modules/a?ref=v1":                "https://github.com/corp/net.git|modules/a|v1",
		"git::https://example.com/a/b.git?ref=release/1.0&depth=1": "https://example.com/a/b.git||release/1.0",
		"git::github.com/corp/net//x":                              "https://github.com/corp/net.git|x|",
		"git@github.com:corp/net.git?ref=abc":                      "ssh://git@github.com/corp/net.git||abc",
		"git::ssh://git@example.com/net.git//x":                    "ssh://git@example.com/net.git|x|",
		"git::git@example.com:corp/net.git//x":                     "ssh://git@example.com/corp/net.git|x|",
		"git::https://example.com/a.git?ref=--upload-pack=x":       "",
		"git::https://example.com/a.git//../x":                     "",
		"git::https://example.com/a.git//modules/*":                "",
		"git::https://example.com/a.git?sshkey=x":                  "",
		"git::ext::sh -c id":                                       "",
		"git::file:///tmp/a":                                       "",
		"https://example.com/a.zip":                                "",
		"s3::https://s3.amazonaws.com/b/a.zip":                     "",
		"./local":                                                  "",
	} {
		got := ""
		if repository, subdir, ref, ok := gitSource(source); ok {
			got = strings.Join([]string{repository, subdir, ref}, "|")
		}
		if got != want {
			t.Errorf("%s: %q, want %q", source, got, want)
		}
	}
}

func TestNewest(t *testing.T) {
	versions := []string{"1.0.0", "1.10.0", "v1.9.0", "2.0.0-rc1", "bad", "0.9"}
	for constraint, want := range map[string]string{"": "1.10.0", "~> 1.9.0": "v1.9.0", "< 1": "0.9", "2.0.0-rc1": "2.0.0-rc1", ">= 2": "", "x": ""} {
		if got, err := newest(versions, constraint); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q, %v", constraint, got, err)
		}
	}
}

// Terraform has written these.
func TestCanonicalConstraints(t *testing.T) {
	for text, want := range map[string]string{
		"": "", "~> 5.0": "~> 5.0", ">= 5": ">= 5.0.0", "= 5.1": "5.1.0", "5.1.0": "5.1.0",
		"~> 5.0, >= 4.1, < 7, >= 4.1.0": ">= 4.1.0, ~> 5.0, < 7.0.0",
	} {
		if got := canonicalConstraints(text); got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}

func TestCheckout(t *testing.T) {
	repository := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...)
		cmd.Dir = repository
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(string(out))
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repository, "main.tf"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		git("add", ".")
		git("commit", "-q", "-m", text)
	}
	git("init", "-q", "-b", "main")
	commit("one")
	git("tag", "v1")
	short := git("rev-parse", "--short", "HEAD")
	commit("two")
	git("branch", "next")
	commit("three")

	i, err := NewModuleInstaller()
	if err != nil {
		t.Fatal(err)
	}
	defer i.Close()
	for ref, want := range map[string]string{"": "three", "v1": "one", "next": "two", short: "one", "none": ""} {
		dir, err := i.checkout(context.Background(), repository, ref)
		text, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
		if (err == nil) != (want != "") || want != "" && string(text) != want {
			t.Errorf("%q: %q, %v", ref, text, err)
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); want != "" && err == nil {
			t.Error("kept the history")
		}
		if again, _ := i.checkout(context.Background(), repository, ref); want != "" && again != dir {
			t.Error("fetched twice")
		}
	}
}
