package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepository(t *testing.T) {
	backend := func(key string) string {
		return "terraform {\n  backend \"s3\" {\n    bucket = \"states\"\n    key    = \"" + key + "\"\n  }\n}\n"
	}
	read := func(key, output string) string {
		return "locals { key = \"" + key + "\" }\ndata \"terraform_remote_state\" \"net\" {\n  backend = \"s3\"\n  config  = { bucket = \"states\", key = local.key, region = \"x\" }\n}\noutput \"o\" { value = data.terraform_remote_state.net.outputs." + output + " }\n"
	}
	net := backend("net") + "output \"vpc_id\" { value = 1 }\n"
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"distinct", map[string]string{"net/main.tf": net, "app/main.tf": backend("app") + read("net", "vpc_id")}, nil},
		{"shared state", map[string]string{"net/main.tf": net, "app/main.tf": backend("net")}, []string{"net/main.tf:2:3 warning [TFCK_BACKEND] This root and app"}},
		{"partial settings", map[string]string{"a/main.tf": "terraform {\n  backend \"s3\" {}\n}\n", "b/main.tf": "terraform {\n  backend \"s3\" {}\n}\n"}, nil},
		{"missing output", map[string]string{"net/main.tf": net, "app/main.tf": read("net", "vpc_ib")}, []string{"app/main.tf:6:22 error [TFCK_BACKEND] The root net that writes this state has no output vpc_ib", "suggestion: vpc_id"}},
		{"unknown producer", map[string]string{"net/main.tf": net, "app/main.tf": read("other", "vpc")}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, text := range tc.files {
				path := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var out, errOut bytes.Buffer
			code := run([]string{"repository", dir, "--fail-on", "warning"}, &out, &errOut)
			if code != min(len(tc.want), 1) || strings.Count(out.String(), "TFCK_") != min(len(tc.want), 1) {
				t.Fatal(code, out.String(), errOut.String())
			}
			for _, want := range tc.want {
				if !strings.Contains(out.String(), want) {
					t.Fatalf("missing %q in %s", want, out.String())
				}
			}
		})
	}
}

func TestLockPlatforms(t *testing.T) {
	for hashes, want := range map[string]bool{"\"h1:a=\"": true, "\"h1:a=\", \"h1:b=\"": false, "\"h1:a=\", \"zh:0\"": false} {
		dir := t.TempDir()
		lock := "provider \"registry.terraform.io/hashicorp/random\" {\n  version = \"3.0.0\"\n  hashes  = [" + hashes + "]\n}\n"
		for name, text := range map[string]string{"main.tf": "locals {}\n", ".terraform.lock.hcl": lock} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		var out, errOut bytes.Buffer
		if code := run([]string{"diagnose", dir}, &out, &errOut); code != 0 || strings.Contains(out.String(), "TFCK_LOCK") != want {
			t.Fatal(hashes, code, out.String(), errOut.String())
		}
	}
}
