package provider

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/mod/sumdb/dirhash"
)

func TestCanceledDiscoverySkipsLockfileAndPackageWork(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	reg, err := Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	_, warnings, err := reg.AttachDiscovered(ctx, t.TempDir())
	if !errors.Is(err, context.Canceled) || len(warnings) != 0 {
		t.Fatalf("discovery looked for a lockfile after cancellation: %v %v", warnings, err)
	}
}

func TestDiscoveryMessageRejectsRawErrors(t *testing.T) {
	err := &os.PathError{Op: "open", Path: filepath.Join(t.TempDir(), "local-provider"), Err: os.ErrPermission}
	if got := DiscoveryMessage(err); got != "Provider discovery failed" {
		t.Fatalf("raw discovery error was not redacted: %q", got)
	}
}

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
	if got, actual, err := verifiedProvider(t.Context(), dir, "test", []string{"h1:other-platform", hash}); err != nil || filepath.Base(got) != binary || actual != hash {
		t.Fatalf("valid package: %q, %v", got, err)
	}
	if got, actual, err := verifiedProvider(t.Context(), dir, "absent", []string{hash}); got != "" || actual != "" || err == nil || !strings.Contains(err.Error(), "exactly one") {
		t.Fatalf("no matching executable: %q, %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("modified notice"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, actual, err := verifiedProvider(t.Context(), dir, "test", []string{hash, "zh:ignored"}); got != "" || actual != "" || err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("tampered package: %q, %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "terraform-provider-test_extra.exe"), []byte("other bytes"), 0700); err != nil {
		t.Fatal(err)
	}
	hashWithDuplicate, err := dirhash.HashDir(packageDir, "", dirhash.Hash1)
	if err != nil {
		t.Fatal(err)
	}
	if got, actual, err := verifiedProvider(t.Context(), dir, "test", []string{hashWithDuplicate}); got != "" || actual != "" || err == nil || !strings.Contains(err.Error(), "exactly one") {
		t.Fatalf("multiple matching executables: %q, %v", got, err)
	}
}
