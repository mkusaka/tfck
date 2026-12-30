package provider

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestGenerateCatalog(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "example.json")
	input := []byte(`{"provider":"registry.terraform.io/example/test","version":"1.0.1","resources":{"test_item":{"label":[{"kind":"enum","values":["ok"]}]}}}`)
	if os.WriteFile(manifest, input, 0600) != nil {
		t.Fatal("write fixture")
	}
	const aws = "testdata/aws-manifest.json"
	var a, b bytes.Buffer
	if GenerateCatalog(&a, aws, manifest) != nil || GenerateCatalog(&b, manifest, aws) != nil || !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Fatal("non-deterministic catalog")
	}
	if bytes.Contains(a.Bytes(), []byte(dir)) || !bytes.Contains(a.Bytes(), []byte("sha256")) {
		t.Fatal("unexpected provenance")
	}
	out := filepath.Join(dir, "catalog.json")
	if os.WriteFile(out, a.Bytes(), 0600) != nil {
		t.Fatal("write catalog")
	}
	r, err := Load("", out)
	if err != nil || len(r.Constraints("test_item", "label")) != 1 {
		t.Fatal("unreadable generated catalog")
	}
	if addr, ver, ok := r.Provenance("aws_sqs_queue"); !ok || addr != "registry.terraform.io/hashicorp/aws" || ver != "4.67.0" {
		t.Fatal("incorrect provenance")
	}
	a.Reset()
	if GenerateCatalog(&a, aws, aws) == nil || a.Len() != 0 {
		t.Fatal("accepted duplicate resource")
	}
}
