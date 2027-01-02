package source

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/mod/module"
)

type schema2Transport func(*http.Request) (*http.Response, error)

func (f schema2Transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type schema2ReadError struct{ closed bool }

func (*schema2ReadError) Read(p []byte) (int, error) {
	return copy(p, "test"), errors.New("read failed")
}
func (r *schema2ReadError) Close() error { r.closed = true; return nil }

func TestRangeRetriesAndClosesBody(t *testing.T) {
	original := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = original })
	for _, mode := range []string{"retry", "always fails", "cancel from transport"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var bodies []*schema2ReadError
			attempts := 0
			http.DefaultClient = &http.Client{Transport: schema2Transport(func(r *http.Request) (*http.Response, error) {
				attempts++
				if mode == "retry" && attempts == 3 {
					return &http.Response{StatusCode: http.StatusPartialContent, Header: http.Header{"Content-Range": []string{"bytes 0-3/4"}}, Body: io.NopCloser(strings.NewReader("test"))}, nil
				}
				if mode == "cancel from transport" {
					cancel()
				}
				body := new(schema2ReadError)
				bodies = append(bodies, body)
				return &http.Response{StatusCode: http.StatusPartialContent, Header: http.Header{"Content-Range": []string{"bytes 0-3/4"}}, Body: body}, nil
			})}
			r := &rangeReader{ctx: ctx, url: "https://example.com/archive.zip"}
			for range 2 {
				got, err := r.chunk(0)
				if mode == "retry" && (string(got) != "test" || err != nil) || mode != "retry" && (got != nil || err == nil) {
					t.Fatalf("chunk = %q, %v", got, err)
				}
			}
			want := 3
			if mode == "cancel from transport" {
				want = 1
			}
			if attempts != want {
				t.Errorf("%d attempts, want %d", attempts, want)
			}
			for _, body := range bodies {
				if !body.closed {
					t.Error("response body left open")
				}
			}
		})
	}
}

func TestProxySelectsOnlyGoFiles(t *testing.T) {
	text := map[string]string{"types.go": "package types", "types_test.go": "package types", "LICENSE": "license", "sub/a.go": "package sub"}
	mod := module.Version{Path: "example.com/module", Version: "v1.0.0"}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for name, content := range text {
		w, err := z.Create(mod.String() + "/types/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	original := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = original })
	http.DefaultClient = &http.Client{Transport: schema2Transport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(buf.Bytes()))
		return w.Result(), nil
	})}
	got, err := new(Proxy).Package(t.Context(), mod, "types")
	if err != nil || len(got) != 1 || string(got["types.go"]) != text["types.go"] {
		t.Fatalf("package contents = %v, %v", got, err)
	}
}

func TestProxyRejectsOversizedPackagesBeforeReading(t *testing.T) {
	const method = 97
	mod := module.Version{Path: "example.com/module", Version: "v1.0.0"}
	body := make([]byte, maxFile)
	for _, tc := range []struct {
		sizes []uint64
		opens int
	}{{[]uint64{maxFile, 1}, 2}, {[]uint64{maxFile + 1}, 0}, {[]uint64{maxFile, maxFile, maxFile, maxFile, 1}, 4}} {
		sizes := tc.sizes
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		total := uint64(0)
		for i, size := range sizes {
			total += size
			if _, err := z.CreateRaw(&zip.FileHeader{Name: fmt.Sprintf("%s/pkg/file%d.go", mod, i), Method: method, UncompressedSize64: size}); err != nil {
				t.Fatal(err)
			}
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		a, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
		if err != nil {
			t.Fatal(err)
		}
		opens, closes := 0, 0
		a.RegisterDecompressor(method, func(io.Reader) io.ReadCloser {
			opens++
			size := sizes[opens-1]
			return &schema2CountingBody{Reader: bytes.NewReader(body[:size]), close: func() { closes++ }}
		})
		p := &Proxy{}
		p.archives.Store(mod, sync.OnceValues(func() (proxyArchive, error) { return proxyArchive{mod.String() + "/pkg": a.File}, nil }))
		got, err := p.Package(t.Context(), mod, "pkg")
		if err != nil || opens != tc.opens || closes != opens || (got != nil) != (total <= maxPackage && sizes[0] <= maxFile) {
			t.Fatalf("size %d: %d files, %v (%d opens, %d closes; want %d opens)", total, len(got), err, opens, closes, tc.opens)
		}
	}
}

type schema2CountingBody struct {
	io.Reader
	close func()
}

func (r *schema2CountingBody) Close() error { r.close(); return nil }
