package provider

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/mod/sumdb/dirhash"
)

func TestPackageDoesNotUseNestedExecutable(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "terraform-provider-sample_docs")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{filepath.Join(root, "terraform-provider-sample"), filepath.Join(parent, "run")} {
		if err := os.WriteFile(name, []byte("static package fixture"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	hash, err := dirhash.HashDir(root, "", dirhash.Hash1)
	if err != nil {
		t.Fatal(err)
	}
	if got, _, err := verifiedProvider(t.Context(), root, "sample", []string{hash}); filepath.Base(got) != "terraform-provider-sample" || err != nil {
		t.Fatalf("nested package file interfered with provider resolution: %q, %v", got, err)
	}
	for name, target := range map[string]string{"dangling": filepath.Join(root, "not-present"), "directory": parent} {
		link := filepath.Join(root, "link")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if got, _, err := verifiedProvider(t.Context(), root, "sample", []string{hash}); got != "" || err != unreadablePackage {
			t.Errorf("%s link: %q, %v", name, got, err)
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLockfileReadLimitAndRegularFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".terraform.lock.hcl")
	target := filepath.Join(root, "another.lock")
	lock := fmt.Sprintf("provider %q {\nversion = \"1.0.0\"\n}\n#", schema2Address)
	lock += strings.Repeat("a", (4<<20)-len(lock))
	if err := os.WriteFile(target, []byte(lock), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if got, _, err := readLockedProviders(t.Context(), root); got != nil || err != unreadableLock {
		t.Fatalf("non-regular lockfile was read: %v, %v", got, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(target, path); err != nil {
		t.Fatal(err)
	}
	if got, warnings, err := readLockedProviders(t.Context(), root); len(got) != 1 || len(warnings) != 0 || err != nil {
		t.Fatalf("lockfile at read limit: %v, %v, %v", got, warnings, err)
	}
}
