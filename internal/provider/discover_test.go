package provider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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

func TestLockfileSelections(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".terraform.lock.hcl")
	read := func(text string) ([]lockedProvider, []error, error) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		return readLockedProviders(t.Context(), root)
	}
	const a = "registry.terraform.io/hashicorp/a"
	provider := func(address, body string) string { return fmt.Sprintf("provider %q {\n%s\n}\n", address, body) }
	for name, text := range map[string]string{
		"syntax":        "provider {",
		"no label":      "provider {\n}\n",
		"two labels":    "provider \"a\" \"b\" {\n}\n",
		"twice":         provider(a, `version = "1.0.0"`) + provider(a, `version = "1.0.0"`),
		"not canonical": provider("hashicorp/a", `version = "1.0.0"`),
		"address":       provider("a/b/c/d", `version = "1.0.0"`),
		"too large":     "#" + strings.Repeat("a", 4<<20),
	} {
		if got, _, err := read(text); err != invalidLock && err != unreadableLock || got != nil {
			t.Error(name, err)
		}
	}
	for name, body := range map[string]string{
		"no version": "", "null": "version = null", "unknown": "version = var.v", "type": "version = []",
		"bad hashes": "version = \"1.0.0\"\nhashes = 1", "not semver": `version = "one"`, "short": `version = "1.0"`,
	} {
		got, warnings, err := read(provider(a, body) + provider(a+"b", `version = "2.0.0"`))
		if err != nil || len(warnings) != 1 || len(got) != 1 || got[0].version != "2.0.0" || !strings.HasPrefix(DiscoveryMessage(warnings[0]), "Provider "+a+": invalid locked version") || warnings[0].Error() != DiscoveryMessage(warnings[0]) {
			t.Error(name, got, warnings, err)
		}
	}
	got, warnings, err := read("other \"x\" {}\n" + provider(builtinTerraform, "") + provider(a, "version = \"1.0.0\"\nhashes = [\"h1:x\", null, \"zh:y\"]") + provider(a+"b", "version = \"1.0.0\"\nhashes = null"))
	if err != nil || len(warnings) != 0 || len(got) != 2 || !slices.Equal(got[0].hashes, []string{"h1:x", "zh:y"}) || got[1].hashes != nil {
		t.Fatal(got, warnings, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readLockedProviders(t.Context(), root); err != unreadableLock || DiscoveryMessage(err) != string(unreadableLock) {
		t.Fatal(err)
	}
}

// An installed package that starts and fails, so that everything up to the
// plugin protocol runs.
func TestDiscoveryWarnings(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a script")
	}
	root := t.TempDir()
	t.Setenv("TF_DATA_DIR", "")
	install := func(data, name string) string {
		t.Helper()
		dir := filepath.Join(root, data, "providers", "registry.terraform.io", "hashicorp", name, "1.0.0", runtime.GOOS+"_"+runtime.GOARCH)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "terraform-provider-"+name+"_v1.0.0"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
			t.Fatal(err)
		}
		hash, err := dirhash.HashDir(dir, "", dirhash.Hash1)
		if err != nil {
			t.Fatal(err)
		}
		return hash
	}
	hashes := map[string]string{
		"main": install(".terraform", "main"),
		"own":  install(OwnDataDir, "own"),
	}
	install(".terraform", "changed")
	hashes["changed"], hashes["absent"], hashes["unhashed"] = cacheTestHash, cacheTestHash, "zh:x"
	var lock strings.Builder
	names := []string{"absent", "changed", "main", "own", "unhashed"}
	for _, name := range names {
		fmt.Fprintf(&lock, "provider \"registry.terraform.io/hashicorp/%s\" {\nversion = \"1.0.0\"\nhashes = [%q]\n}\n", name, hashes[name])
	}
	if err := os.WriteFile(filepath.Join(root, ".terraform.lock.hcl"), []byte(lock.String()), 0600); err != nil {
		t.Fatal(err)
	}
	attach := func() map[string]string {
		t.Helper()
		r, err := Load("", "")
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		cached, warnings, err := r.AttachDiscovered(t.Context(), root)
		if err != nil || len(cached) != 0 || len(warnings) != len(names) {
			t.Fatal(cached, warnings, err)
		}
		out := map[string]string{}
		for _, w := range warnings {
			message, ok := strings.CutPrefix(w.Error(), "Provider registry.terraform.io/hashicorp/")
			name, reason, _ := strings.Cut(message, ": ")
			if !ok || strings.Contains(reason, root) {
				t.Fatal(w)
			}
			out[name] = strings.TrimSuffix(reason, initProvider)
		}
		return out
	}
	const failed, missing = "provider startup or schema retrieval failed", "installed package is missing for this platform"
	got := attach()
	if got["main"] != failed || got["own"] != failed || got["absent"] != missing || !strings.Contains(got["changed"], "does not match") || !strings.Contains(got["unhashed"], noPackageHash) {
		t.Fatal(got)
	}
	// Another data directory, relative to the root or not.
	for _, data := range []string{"elsewhere", filepath.Join(root, "elsewhere")} {
		t.Setenv("TF_DATA_DIR", data)
		if got := attach(); got["main"] != missing || got["own"] != failed {
			t.Fatal(data, got)
		}
	}
	// The reason of the main directory stays if tfck has nothing installed.
	t.Setenv("TF_DATA_DIR", "")
	if err := os.RemoveAll(filepath.Join(root, OwnDataDir)); err != nil {
		t.Fatal(err)
	}
	if got := attach(); got["own"] != missing || got["main"] != failed {
		t.Fatal(got)
	}
}

func TestPackageContents(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), mode); err != nil {
			t.Fatal(err)
		}
	}
	verify := func() (string, error) {
		t.Helper()
		hash, err := dirhash.HashDir(dir, "", dirhash.Hash1)
		if err != nil {
			t.Fatal(err)
		}
		got, _, err := verifiedProvider(t.Context(), dir, "x", []string{hash})
		return filepath.Base(got), err
	}
	// Neither a file without the permission, nor one in a subdirectory, nor
	// another name is the provider.
	write("terraform-provider-x_notes", 0600)
	write("sub/terraform-provider-x_v2", 0700)
	write("terraform-provider-y_v1", 0700)
	write("run", 0700)
	if runtime.GOOS == "windows" {
		t.Skip("permissions")
	}
	if got, err := verify(); err == nil {
		t.Fatal(got)
	}
	write("terraform-provider-x_v1", 0700)
	if got, err := verify(); err != nil || got != "terraform-provider-x_v1" {
		t.Fatal(got, err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if got, _, err := verifiedProvider(canceled, dir, "x", []string{cacheTestHash}); got != "" || err == nil {
		t.Fatal(got, err)
	}
	if _, err := (packageFile{ctx: canceled}).Read(nil); err != context.Canceled {
		t.Fatal(err)
	}
	// A link to a directory cannot be hashed.
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "linked")); err != nil {
		t.Fatal(err)
	}
	if got, _, err := verifiedProvider(t.Context(), dir, "x", []string{cacheTestHash}); got != "" || err != unreadablePackage {
		t.Fatal(got, err)
	}
}
