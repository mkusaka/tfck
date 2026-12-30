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
	const item = "registry.terraform.io/example/test/test_item"
	if err != nil || len(r.Constraints(item, "label")) != 1 {
		t.Fatal("unreadable generated catalog")
	}
	if addr, ver, ok := r.Provenance("aws_sqs_queue"); !ok || addr != "registry.terraform.io/hashicorp/aws" || ver != "4.67.0" {
		t.Fatal("incorrect provenance")
	}
	view := r.WithProviderPins(map[string]string{"registry.terraform.io/hashicorp/aws": "5.0.0"})
	if len(view.Constraints("aws_sqs_queue", "delay_seconds")) != 0 || len(view.Constraints(item, "label")) != 1 || len(r.Constraints("aws_sqs_queue", "delay_seconds")) != 1 {
		t.Fatal("provider lock did not isolate the mismatched constraints")
	}
	if ds := view.Validate(t.Context(), item, nil); len(ds) != 0 {
		t.Fatal("unrelated provider was deferred")
	}
	a.Reset()
	if GenerateCatalog(&a, aws, aws) == nil || a.Len() != 0 {
		t.Fatal("accepted duplicate resource")
	}
}
