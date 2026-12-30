package provider

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/mod/sumdb/dirhash"
)

func TestVerifyInstalledProvider(t *testing.T) {
	const binary = "terraform-provider-test_v1.2.3_x5.exe"
	const hash = "h1:i1iU/UH9Vq2Rib0xM121wT90xWY5Vy8mv4B5OyM579g="
	packageDir := t.TempDir()
	dir := packageDir
	if err := os.Mkdir(filepath.Join(dir, "a"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{binary: "plugin bytes", "a/note": "nested", "a.txt": "notice"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(t.TempDir(), "linked-package")
	if err := os.Symlink(dir, link); err == nil {
		dir = link
	} else {
		t.Logf("could not create a package link: %v", err)
	}
	if got, err := verifiedProvider(dir, "test", []string{"h1:other-platform", hash}); err != nil || filepath.Base(got) != binary {
		t.Fatalf("valid package: %q, %v", got, err)
	}
	if got, err := verifiedProvider(dir, "absent", []string{hash}); got != "" || err == nil || !strings.Contains(err.Error(), "exactly one") {
		t.Fatalf("no matching executable: %q, %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("modified notice"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := verifiedProvider(dir, "test", []string{hash, "zh:ignored"}); got != "" || err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("tampered package: %q, %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "terraform-provider-test_extra.exe"), []byte("other bytes"), 0700); err != nil {
		t.Fatal(err)
	}
	hashWithDuplicate, err := dirhash.HashDir(packageDir, "", dirhash.Hash1)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := verifiedProvider(dir, "test", []string{hashWithDuplicate}); got != "" || err == nil || !strings.Contains(err.Error(), "exactly one") {
		t.Fatalf("multiple matching executables: %q, %v", got, err)
	}
}
