package analysis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
	"github.com/mkusaka/tfck/internal/provider/source"
)

// A name whose pattern has no colon is no ARN, whatever its value is.
func TestReferencesThatNeverFit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schema.json")
	const str = `{"type":"string","optional":true}`
	if err := os.WriteFile(path, []byte(`{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/example":{"provider":{"block":{}},"resource_schemas":{
		"example_role":{"block":{"attributes":{"name":`+str+`,"label":`+str+`,"id":{"type":"string","computed":true},"arn":{"type":"string","computed":true}}}},
		"example_cluster":{"block":{"attributes":{"user_id":`+str+`,"role_id":`+str+`,"role_arn":`+str+`,"label":`+str+`}}}}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	const key = "registry.terraform.io/hashicorp/example/"
	facts := provider.SourceFacts{Types: map[string]source.Facts{
		key + "example_role":    {ID: "^/?accounts/[^/]+/roles/[^/]+/?$", Limits: map[string][]source.Limit{"name": {{Kind: "regex", Pattern: "^[a-z-]+$"}}}},
		key + "example_cluster": {Limits: map[string][]source.Limit{"role_arn": {{Kind: "format", Pattern: "ARN", Optional: true}}, "role_id": {{Kind: "regex", Pattern: "^/?accounts/[^/]+/roles/[^/]+/?$"}}, "user_id": {{Kind: "regex", Pattern: "^/?accounts/[^/]+/groups/[^/]+/?$"}}}},
	}}
	const prefix = "variable \"name\" { type = string }\n"
	role := func(body string) string { return prefix + "resource \"example_role\" \"a\" {\n" + body + "\n}\n" }
	cluster := func(expr string) string { return "resource \"example_cluster\" \"a\" {\nrole_arn = " + expr + "\n}\n" }
	named := role("name = var.name")
	for _, tc := range []struct{ name, source, child, want string }{
		{"name", named + cluster("example_role.a.name"), "", "example_role.a.arn"},
		{"name for a path", named + "resource \"example_cluster\" \"a\" {\nrole_id = example_role.a.name\n}\n", "", "example_role.a.id"},
		{"id", named + "resource \"example_cluster\" \"a\" {\nrole_id = example_role.a.id\n}\n", "", ""},
		{"id of another kind", named + "resource \"example_cluster\" \"a\" {\nuser_id = example_role.a.id\n}\n", "", "groups"},
		{"wrong value in a resource that may not exist", "variable \"on\" { type = bool }\nlocals { id = \"\" }\nresource \"example_cluster\" \"a\" {\ncount = var.on ? 1 : 0\nuser_id = \"${local.id}x\"\n}\n", "", ""},
		{"arn", named + cluster("example_role.a.arn"), "", ""},
		{"argument without limits", role("label = var.name") + cluster("example_role.a.label"), "", ""},
		{"argument that is not set", role("") + cluster("example_role.a.name"), "", ""},
		{"target without limits", named + "resource \"example_cluster\" \"a\" {\nlabel = example_role.a.name\n}\n", "", ""},
		{"local", named + "locals { role = example_role.a.name }\n" + cluster("local.role"), "", "example_role.a.arn"},
		{"count", role("count = 2\nname = \"${var.name}-${count.index}\"") + cluster("example_role.a[0].name"), "", "example_role.a.arn"},
		{"for_each", role("for_each = toset([\"x\"])\nname = \"${var.name}-${each.key}\"") + cluster("example_role.a[\"x\"].name"), "", "example_role.a.arn"},
		{"one arm", named + "variable \"on\" { type = bool }\n" + cluster("var.on ? example_role.a.name : example_role.a.arn"), "", "example_role.a.arn"},
		{"part of a text", named + cluster("\"arn:aws:iam::123456789012:role/${example_role.a.name}\""), "", ""},
		{"module", named + "module \"c\" {\nsource = \"./c\"\nrole = example_role.a.name\n}\n", "variable \"role\" { type = string }\n" + cluster("var.role"), "example_role.a.arn"},
		{"module that validates", named + "module \"c\" {\nsource = \"./c\"\nrole = example_role.a.name\n}\n", "variable \"role\" {\ntype = string\nvalidation {\ncondition = startswith(var.role, \"arn:\")\nerror_message = \"m\"\n}\n}\n" + cluster("var.role"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg, err := provider.Load(path, "")
			if err != nil {
				t.Fatal(err)
			}
			files := map[string]string{}
			if tc.child != "" {
				files["c/main.tf"] = tc.child
			}
			opt := withFiles(t, snapshot(t, tc.source), files)
			reg.WithSource(facts)
			opt.Provider = reg
			found := ""
			for _, d := range check(t, opt).Diagnostics {
				if d.Code == "TFCK_VALUE" {
					found += d.Expected
				} else if d.Severity == "error" {
					t.Errorf("%+v", d)
				}
			}
			if tc.want == "" && found != "" || tc.want != "" && strings.Count(found, tc.want) != 1 {
				t.Errorf("got %q, want %q", found, tc.want)
			}
		})
	}
}
