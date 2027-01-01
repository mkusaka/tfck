package source

import (
	"bytes"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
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
