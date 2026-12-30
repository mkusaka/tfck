package provider

import (
	"os"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/zclconf/go-cty/cty"
)

func TestLiveProvider(t *testing.T) {
	local, random := os.Getenv("TFCK_TEST_LOCAL"), os.Getenv("TFCK_TEST_RANDOM")
	if local == "" || random == "" {
		t.Skip("run integration.sh for provider handshakes")
	}
	binary := os.Getenv("TFCK_TEST_FIXTURE")
	if binary == "" {
		t.Fatal("missing v6 provider fixture")
	}
	r, _ := Load("", "")
	defer r.Close()
	for _, path := range []string{local, random} {
		if err := r.Attach(t.Context(), path); err != nil {
			t.Fatal(err)
		}
	}

	if err := r.Attach(t.Context(), binary); err != nil {
		t.Fatal(err)
	}
	if r.clients[0].raw.AsV5Client() == nil || r.clients[2].raw.AsV6Client() == nil {
		t.Fatal("unexpected protocol")
	}
	for _, tc := range []struct {
		resource string
		attrs    map[string]cty.Value
		field    string
		invalid  cty.Value
	}{
		{"local_file", map[string]cty.Value{"filename": cty.StringVal("example.txt"), "content": cty.StringVal("example")}, "file_permission", cty.StringVal("9999")},
		{"random_string", map[string]cty.Value{"length": cty.NumberIntVal(10)}, "length", cty.NumberIntVal(0)},
		{"fixture_item", map[string]cty.Value{"label": cty.StringVal("ok")}, "label", cty.StringVal("sensitive")},
	} {
		if ds := r.Validate(t.Context(), tc.resource, tc.attrs); len(ds) != 0 {
			t.Fatalf("%s positive case: %v", tc.resource, ds)
		}
		tc.attrs[tc.field] = tc.invalid
		ds := r.Validate(t.Context(), tc.resource, tc.attrs)
		if len(ds) == 0 || ds[0].Code != "TFCK-V010" || ds[0].Severity != "error" || ds[0].Attribute != tc.field || ds[0].Message != "Provider rejected this configuration." {
			t.Fatalf("%s negative case: %v", tc.resource, ds)
		}
	}
}

func TestPathRedaction(t *testing.T) {
	p := tftypes.NewAttributePath().WithAttributeName("tags").WithElementKeyString("secret").WithAttributeName("value")
	if got := rpcDiagnostic(false, p).Attribute; got != "tags.value" {
		t.Fatal("unexpected path")
	}
}
