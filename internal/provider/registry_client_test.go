package provider

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func zipped(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, text := range files {
		w, err := z.Create(name)
		if err == nil {
			_, err = w.Write(text)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestRegistryClient(t *testing.T) {
	t.Setenv("TFCK_CACHE_DIR", t.TempDir())
	here := fmt.Sprintf(`[{"os":%q,"arch":%q}]`, runtime.GOOS, runtime.GOARCH)
	var pkg []byte
	shasum, link := "", "/files/p.zip"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/terraform.json":
			fmt.Fprint(w, `{"providers.v1":"/api/"}`)
		case "/api/corp/fixture/versions":
			fmt.Fprintf(w, `{"versions":[{"version":"1.9.0","platforms":%[1]s},{"version":"1.10.0","platforms":%[1]s},{"version":"2.0.0","platforms":[{"os":"none","arch":"none"}]},{"version":"3.0.0-beta1","platforms":%[1]s}]}`, here)
		case "/api/corp/fixture/1.10.0/download/" + runtime.GOOS + "/" + runtime.GOARCH:
			fmt.Fprintf(w, `{"shasum":%q,"download_url":%q}`, shasum, link)
		case "/files/p.zip":
			_, _ = w.Write(pkg)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	previous := http.DefaultClient
	http.DefaultClient = server.Client()
	defer func() { http.DefaultClient = previous }()
	address := strings.TrimPrefix(server.URL, "https://") + "/corp/fixture"

	for constraint, want := range map[string]string{"": "1.10.0", "~> 1.9.0": "1.9.0", "0.1.0": "0.1.0", "> 1.10": ""} {
		if got, err := FindRelease(t.Context(), address, constraint); got.Version != want || (err == nil) != (want != "") {
			t.Errorf("%q: %v, %v", constraint, got, err)
		}
	}
	p := Release{address, "1.10.0"}
	try := func(files map[string][]byte, want string) {
		t.Helper()
		pkg = zipped(t, files)
		if shasum = fmt.Sprintf("%x", sha256.Sum256(pkg)); want == "checksum" {
			shasum = strings.Repeat("0", 64)
		}
		if _, err := p.CacheSchemas(t.Context()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	const binary = "terraform-provider-fixture_v1.10.0"
	try(map[string][]byte{binary: nil}, "checksum")
	try(map[string][]byte{"README.md": nil}, "invalid provider package")
	try(map[string][]byte{binary: nil, "../outside": nil}, "invalid provider package")
	try(map[string][]byte{binary: nil, "terraform-provider-fixture": nil}, "invalid provider package")
	link = "http://127.0.0.1/p.zip"
	try(map[string][]byte{binary: nil}, "unexpected registry response")
	link = "/files/p.zip"
	if _, err := (Release{address, "9.9.9"}).CacheSchemas(t.Context()); err == nil || !strings.Contains(err.Error(), "404") {
		t.Error(err)
	}

	fixture := os.Getenv("TFCK_TEST_FIXTURE")
	if fixture == "" {
		t.Skip("set TFCK_TEST_FIXTURE to install an executable")
	}
	text, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	pkg = zipped(t, map[string][]byte{binary: text, "LICENSE": nil})
	shasum = fmt.Sprintf("%X", sha256.Sum256(pkg))
	hash, err := p.CacheSchemas(t.Context())
	if err != nil || !strings.HasPrefix(hash, "h1:") {
		t.Fatal(hash, err)
	}
	server.Close()
	if again, err := p.CacheSchemas(t.Context()); err != nil || again != hash {
		t.Error("the cache was not used:", again, err)
	}
}

func TestUnpackPages(t *testing.T) {
	archive := func(names ...string) *bytes.Buffer {
		var b bytes.Buffer
		z := gzip.NewWriter(&b)
		w := tar.NewWriter(z)
		for _, name := range names {
			if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: 2, Typeflag: tar.TypeReg}); err != nil {
				t.Fatal(err)
			}
			fmt.Fprint(w, "ok")
		}
		if err := w.Close(); err != nil || z.Close() != nil {
			t.Fatal(err)
		}
		return &b
	}
	dir := t.TempDir()
	got, err := unpackPages(archive("p-1/docs/contributing.md", "p-1/website/docs/r/a.html.markdown", "p-1/website/docs/cdktf/go/a.md", "p-1/README.md", "p-1/website/docs/x.go", "p-1/docs/../../../evil.md"), dir)
	if want := []string{"website/docs/r/a.html.markdown"}; err != nil || !slices.Equal(got, want) {
		t.Error(got, err)
	}
	if text, err := os.ReadFile(filepath.Join(dir, "website/docs/r/a.html.markdown")); err != nil || string(text) != "ok" {
		t.Error(string(text), err)
	}
	if got, err := unpackPages(archive("p-1/docs/index.md"), t.TempDir()); err != nil || len(got) != 1 {
		t.Error(got, err)
	}
	if got, err := unpackPages(archive("p-1/README.md"), t.TempDir()); err == nil {
		t.Error(got)
	}
}
