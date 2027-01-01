package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/magodo/terraform-client-go/tfclient/typ"
	"github.com/zclconf/go-cty/cty"
)

func TestRangeReader(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for _, size := range []int{1, rangeSize - 1, rangeSize, 2*rangeSize + 5} {
		data := make([]byte, size)
		for i := range data {
			data[i] = byte(random.Uint32())
		}
		var mu sync.Mutex
		var ranges []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("User-Agent") != "tfck" {
				t.Error("user agent", r.Header.Get("User-Agent"))
			}
			mu.Lock()
			ranges = append(ranges, r.Header.Get("Range"))
			mu.Unlock()
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
		}))
		r := &rangeReader{ctx: t.Context(), url: server.URL, chunks: map[int64][]byte{}}
		if _, err := r.chunk(0); err != nil || r.size != int64(size) {
			t.Fatal(r.size, err)
		}
		reference := bytes.NewReader(data)
		for range 100 {
			off, n := int64(random.IntN(size+3)), 1+random.IntN(rangeSize+9)
			got, want := make([]byte, n), make([]byte, n)
			gotN, gotErr := r.ReadAt(got, off)
			wantN, wantErr := reference.ReadAt(want, off)
			if gotN != wantN || gotErr != wantErr || !bytes.Equal(got, want) {
				t.Fatalf("size %d, ReadAt(%d, %d) = %d, %v; want %d, %v", size, n, off, gotN, gotErr, wantN, wantErr)
			}
		}
		// A read that ends with the file is complete.
		if n, err := r.ReadAt(make([]byte, size), 0); n != size || err != nil {
			t.Fatal(n, err)
		}
		server.Close()
		// Each chunk was downloaded once.
		if len(ranges) != (size+rangeSize-1)/rangeSize || ranges[0] != fmt.Sprintf("bytes=0-%d", rangeSize-1) {
			t.Fatal(size, ranges)
		}
		if size > 2*rangeSize && (len(ranges) != 3 || !strings.Contains(strings.Join(ranges, " "), fmt.Sprintf("bytes=%d-%d", rangeSize, 2*rangeSize-1))) {
			t.Fatal(ranges)
		}
	}
}

func TestRangeReaderFailures(t *testing.T) {
	answer := func(status int, total, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			if total != "" {
				w.Header().Set("Content-Range", "bytes 0-3/"+total)
			}
			w.WriteHeader(status)
			io.WriteString(w, body)
		}
	}
	for name, tc := range map[string]struct {
		handler http.HandlerFunc
		size    int64
		want    string
	}{
		"whole file":    {answer(200, "4", "abcd"), 0, "download failed with status 200"},
		"no range":      {answer(206, "", "abcd"), 0, "download failed with status 206"},
		"unknown total": {answer(206, "*", "abcd"), 0, "download failed with status 206"},
		"changed file":  {answer(206, "4", "abcd"), 5, "download failed with status 206"},
		"short":         {answer(206, "4", "abc"), 0, "download failed"},
	} {
		server := httptest.NewServer(tc.handler)
		r := &rangeReader{ctx: t.Context(), url: server.URL, size: tc.size, chunks: map[int64][]byte{}}
		if b, err := r.chunk(0); b != nil || err == nil || err.Error() != tc.want || len(r.chunks) != 0 {
			t.Error(name, b, err)
		}
		if tc.size != 0 {
			if n, err := r.ReadAt(make([]byte, 2), 0); n != 0 || err == nil {
				t.Error(name, n, err)
			}
		}
		server.Close()
		if _, err := r.chunk(0); err == nil || err.Error() != "download failed" {
			t.Error(name, "closed server", err)
		}
	}
	if _, err := (&rangeReader{ctx: t.Context(), url: "://private"}).chunk(0); err == nil || err.Error() != "invalid address" {
		t.Error(err)
	}
}

func TestDownload(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ok" {
			http.Error(w, "private body", http.StatusNotFound)
			return
		}
		io.WriteString(w, r.Header.Get("User-Agent"))
	}))
	body, err := download(t.Context(), server.URL+"/ok")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(body)
	body.Close()
	if string(got) != "tfck" {
		t.Fatalf("user agent %q", got)
	}
	if body, err := download(t.Context(), server.URL+"/missing"); body != nil || err == nil || err.Error() != "download failed with status 404" {
		t.Error(body, err)
	}
	server.Close()
	for url, want := range map[string]string{server.URL: "download failed", "://private": "invalid address"} {
		if body, err := download(t.Context(), url); body != nil || err == nil || err.Error() != want {
			t.Error(body, err)
		}
	}
}

func lockFile(t *testing.T, root string, providers ...string) {
	t.Helper()
	var out strings.Builder
	for i := 0; i+1 < len(providers); i += 2 {
		fmt.Fprintf(&out, "provider %q {\nversion = %q\nhashes = [%q]\n}\n", providers[i], providers[i+1], cacheTestHash)
	}
	if err := os.WriteFile(filepath.Join(root, ".terraform.lock.hcl"), []byte(out.String()), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestSourceFactsFiles(t *testing.T) {
	t.Setenv("TFCK_CACHE_DIR", filepath.Join(t.TempDir(), "schemas"))
	const address, version = "registry.example/test/facts", "1.0.0"
	facts := map[string]ArgumentFacts{"sample_item": {Replace: []string{"name"}, Defaults: map[string]string{"size": "1"}, Planned: []string{"id"}}}
	if types, partial := readReplacements(address, version); types != nil || partial {
		t.Fatal(types)
	}
	if err := writeReplacements(lockedProvider{address: address, version: version}, facts, true); err != nil {
		t.Fatal(err)
	}
	path := replacementPath(address, version)
	for range 2 {
		if types, partial := readReplacements(address, version); !reflect.DeepEqual(types, facts) || !partial {
			t.Fatal(types, partial)
		}
	}
	if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 1 {
		t.Fatal(entries, err)
	}
	// The second read does not decode the file again.
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), int(info.Size())), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if types, _ := readReplacements(address, version); !reflect.DeepEqual(types, facts) {
		t.Fatal("decoded the file again")
	}
	for i, wrong := range []replacementFile{
		{Address: "registry.example/test/other", Format: replacementFormat},
		{Version: "9.9.9", Format: replacementFormat},
		{Format: replacementFormat - 1},
	} {
		version := "2.0." + strconv.Itoa(i)
		if wrong.Address == "" {
			wrong.Address = address
		}
		if wrong.Version == "" {
			wrong.Version = version
		}
		wrong.Types, wrong.Partial = facts, true
		data, _ := json.Marshal(wrong)
		for _, data := range [][]byte{data, []byte("{")} {
			if err := os.WriteFile(replacementPath(address, version), data, 0600); err != nil {
				t.Fatal(err)
			}
			if types, partial := readReplacements(address, version); types != nil || partial {
				t.Error("accepted", string(data))
			}
		}
	}
	// A directory in the way of the file, then in the way of its parent.
	if err := os.Mkdir(replacementPath(address, "3.0.0"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeReplacements(lockedProvider{address: address, version: "3.0.0"}, facts, false); err != errSchemaCacheWrite {
		t.Fatal(err)
	}
	if types, _ := readReplacements(address, "3.0.0"); types != nil {
		t.Fatal(types)
	}
	if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 5 {
		t.Fatal("temporary file left", entries, err)
	}
	root := t.TempDir()
	if got := LockedSourceFacts(t.Context(), root); len(got.Versions)+len(got.Types) != 0 {
		t.Fatal(got)
	}
	lockFile(t, root, address, version, "registry.example/test/unread", "1.0.0")
	want := SourceFacts{map[string]string{address: version}, map[string]ArgumentFacts{ResourceKey(address, "sample_item"): facts["sample_item"]}}
	if got := LockedSourceFacts(t.Context(), root); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TFCK_CACHE_DIR", blocked)
	if err := writeReplacements(lockedProvider{address: address, version: version}, facts, false); err != errSchemaCacheWrite {
		t.Fatal(err)
	}
}

// Only the branches that need no download. A public provider with a cached
// resource would be fetched from the real registry.
func TestReadProviderSourcesOffline(t *testing.T) {
	t.Setenv("TFCK_CACHE_DIR", filepath.Join(t.TempDir(), "schemas"))
	const private, public, done, partial = "registry.example/test/sample", publicRegistry + "/test/empty", "registry.example/test/done", publicRegistry + "/test/old"
	block := tfjson.Schema{Block: &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{"name": {AttributeType: cty.String, Optional: true}}}}
	for address, schema := range map[string]*typ.GetProviderSchemaResponse{
		private: {ResourceTypes: map[string]tfjson.Schema{"sample_item": block}},
		// Neither kind has arguments that could replace anything.
		public: {Actions: map[string]tfjson.Schema{"empty_action": block}, EphemeralResourceTypes: map[string]tfjson.Schema{"empty_token": block}},
	} {
		if err := writeSchemaCache(t.Context(), cacheIdentity{address, "1.0.0", cacheTestHash, schemaCacheFormat}, schema); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeReplacements(lockedProvider{address: done, version: "1.0.0"}, map[string]ArgumentFacts{}, false); err != nil {
		t.Fatal(err)
	}
	if err := writeReplacements(lockedProvider{address: partial, version: "1.0.0"}, map[string]ArgumentFacts{}, true); err != nil {
		t.Fatal(err)
	}
	root, base := t.TempDir(), t.TempDir()
	lockFile(t, root, private, "1.0.0", public, "1.0.0", done, "1.0.0")
	lockFile(t, base, done, "0.9.0", partial, "1.0.0")
	var log strings.Builder
	if err := ReadProviderSources(t.Context(), root, base, &log); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	for _, want := range []string{
		"Provider source already read: " + done + " 1.0.0",
		"Provider source unavailable: " + private + " 1.0.0: only providers of the public registry are supported",
		"Provider source unavailable: " + public + " 1.0.0: no cached schema",
		// An incomplete result is read again.
		"Provider source unavailable: " + partial + " 1.0.0: no cached schema",
		"Provider source unavailable: " + done + " 0.9.0: only providers of the public registry are supported",
	} {
		if n := strings.Count(log.String(), want); n != 1 {
			t.Error(n, want, lines)
		}
	}
	if len(lines) != 5 {
		t.Fatal(lines)
	}
	// What both select is read once.
	log.Reset()
	if err := ReadProviderSources(t.Context(), root, root, &log); err != nil || strings.Count(log.String(), "\n") != 3 {
		t.Fatal(err, log.String())
	}
	log.Reset()
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := ReadProviderSources(canceled, root, "", &log); err == nil {
		t.Fatal("ignored cancellation", log.String())
	}
	if err := os.WriteFile(filepath.Join(root, ".terraform.lock.hcl"), []byte("provider {"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := ReadProviderSources(t.Context(), root, "", &log); err == nil {
		t.Fatal("ignored a broken lockfile")
	}
}
