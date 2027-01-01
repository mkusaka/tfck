package testutil

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"testing"
)

// SourceArchive packs files as GitHub does, below one directory.
func SourceArchive(t testing.TB, files map[string]string) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	z := gzip.NewWriter(&out)
	w := tar.NewWriter(z)
	for name, text := range files {
		if err := w.WriteHeader(&tar.Header{Name: "provider-1.0/" + name, Typeflag: tar.TypeReg, Mode: 0600, Size: int64(len(text))}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	if w.Close() != nil || z.Close() != nil {
		t.Fatal("cannot write the archive")
	}
	return &out
}
