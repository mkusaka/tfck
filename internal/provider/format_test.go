package provider

import (
	"testing"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/zclconf/go-cty/cty"
)

func TestFormats(t *testing.T) {
	for name, tc := range map[string]struct{ good, bad []string }{
		"JSON":          {[]string{"", "{}", "1", `"a"`, "[1]"}, []string{"{", "a", "{} {}", " "}},
		"IP address":    {[]string{"10.0.0.1", "::1"}, []string{"", "10.0.0.285", "10.0.0.0/8", "a"}},
		"IPv4 address":  {[]string{"10.0.0.1", "::ffff:10.0.0.1"}, []string{"", "::1", "a"}},
		"CIDR block":    {[]string{"10.0.0.1/8", "::/0"}, []string{"", "10.0.0.1", "10.0.0.0/33"}},
		"RFC 3339 time": {[]string{"2027-01-01T00:00:00Z", "2027-01-01T00:00:00+09:00"}, []string{"", "2027-01-01", "2027-13-01T00:00:00Z"}},
		"duration":      {[]string{"30m", "1h30m", "0"}, []string{"", "30", "1d", "10 minutes"}},
		"ARN":           {[]string{"arn:aws:iam::123456789012:role/a:b"}, []string{"", "role/a", "arn:aws:iam"}},
		"base64":        {[]string{"YQ=="}, []string{"", "a"}},
		"URL":           {[]string{"https://a.example/b"}, []string{"", "a.example", "http://a.example", "https://"}},
	} {
		c := Constraint{Kind: "format", Pattern: name, Values: []string{"https"}}
		for _, text := range tc.good {
			if !c.formatted(text) {
				t.Errorf("%s: %q is valid", name, text)
			}
		}
		for _, text := range tc.bad {
			if c.formatted(text) {
				t.Errorf("%s: %q is invalid", name, text)
			}
		}
	}
}

func TestTimeouts(t *testing.T) {
	str := &tfjson.SchemaAttribute{AttributeType: cty.String, Optional: true}
	compiled := mustCompile(t, &tfjson.SchemaBlock{NestedBlocks: map[string]*tfjson.SchemaBlockType{
		"timeouts": {NestingMode: tfjson.SchemaNestingModeSingle, Block: &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{"create": str, "delete": str}}},
	}})
	key := ResourceKey("registry.terraform.io/hashicorp/x", "x_queue")
	r := &Registry{types: map[string]*block{key: compiled}}
	for text, valid := range map[string]bool{"30m": true, "30": false, "": false} {
		ds := r.ValidateBlocks(t.Context(), key, map[string]cty.Value{"timeouts": cty.DynamicVal}, NestedBlocks{"timeouts": {Instances: []BlockInstance{{Value: cty.ObjectVal(map[string]cty.Value{"create": cty.StringVal(text)})}}}})
		if valid != (len(ds) == 0) || !valid && (ds[0].Code != "TFCK-V007" || ds[0].Attribute != "timeouts.create") {
			t.Errorf("%q: %+v", text, ds)
		}
	}
}
