package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

const acmeSchema = `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/acme/acme":{"resource_schemas":{
"acme_queue":{"version":0,"block":{"attributes":{
"id":{"type":"string","computed":true},"name":{"type":"string","required":true},"policy":{"type":"string","optional":true},
"size":{"type":"number","optional":true},"tags":{"type":["map","string"],"optional":true}}}}}}}}`

func TestDocuments(t *testing.T) {
	root := t.TempDir()
	const fence = "```"
	page := strings.Join([]string{
		"# Queue", "", fence + "terraform",
		`resource "acme_queue" "q" {`, // Without the required name.
		"  ...",
		"  colour = 1",
		`  policy = file("policy.json")`,
		"  size   = acme_queue.other.sise",
		"  tags   = { a = acme_queue.shared.id, b = acme_queue.many[0].id, c = var.x }",
		"}", fence, "",
		fence + "hcl", `name = "an excerpt without a block"`, fence, "",
		"> " + fence + "tf", `> resource "acme_queue" "shared" {`, `>   size = "many"`, "> }", `> resource "acme_gone" "x" {}`, "> " + fence, "",
		fence + "json", "{ resource {", fence, "",
		fence + "hcl", "moved {", "  from = acme_queue.old", "  to   = acme_queue.new", "}", "removed {", "  from = acme_queue.gone", "  lifecycle {", "    destroy = false", "  }", "}", fence, "",
	}, "\n")
	files := map[string]string{"schema.json": acmeSchema, "docs/queue.md": page, "main.tf": ""}
	for i := range 20 { // Pages share the schemas.
		files[fmt.Sprintf("more/%d.md", i)] = page
	}
	fixFixture(t, root, files)
	t.Chdir(root)
	code, out, stderr := runAt(t, "docs/*.md --schema schema.json --offline")
	want := []string{
		"docs/queue.md:6:3 error [TFCK-V001] Unsupported provider argument or block colour.",
		"docs/queue.md:7:12 warning [TFCK_EXPRESSION] The file that file reads is not checked",
		"docs/queue.md:8:12 warning [TFCK_REFERENCE] acme_queue.other is not declared on this page",
		"docs/queue.md:8:28 error [TFCK_EXPRESSION] Unsupported attribute sise",
		"docs/queue.md:9:44 warning [TFCK_REFERENCE] acme_queue.many is not declared on this page",
		"docs/queue.md:9:71 warning [TFCK_REFERENCE] var.x is not declared on this page",
		"docs/queue.md:19:12 error [TFCK-V006] Value cannot be converted to the provider's declared type (size).",
		"docs/queue.md:21:12 error [TFCK-V013] The provider has no such resource type",
		"4 errors, 0 deferred, 0 suppressed",
	}
	var got []string
	for line := range strings.Lines(out) {
		if !strings.HasPrefix(line, "  ") {
			got = append(got, strings.TrimSpace(line))
		}
	}
	if code != 1 || stderr != "" || strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%d %s\n%s", code, stderr, strings.Join(got, "\n"))
	}
	if code, out, _ := runAt(t, "more/*.md --schema schema.json --offline --level error"); code != 1 || !strings.Contains(out, "80 errors") {
		t.Error(code, out)
	}
	for _, args := range []string{"docs/queue.md main.tf", "docs/queue.md --fix", "docs/queue.md -k resource", "docs/none.md", "none/*.md"} {
		if code, _, stderr := runAt(t, args); code != 2 || stderr == "" {
			t.Errorf("%s: %d %s", args, code, stderr)
		}
	}
}

func TestDocumentProviders(t *testing.T) {
	binaries := []string{"terraform-provider-acme", "corp/other=x/terraform-provider-none_v1"}
	root := t.TempDir()
	fixFixture(t, root, map[string]string{"index.md": `acme = { source = "Corp/acme" }`, "q.md": "```hcl\nresource \"fixture_item\" \"x\" { colour = 1 }\n```\n"})
	t.Chdir(root)
	if got, err := addressed(binaries, []string{"none.md", "index.md"}); err != nil || got[0] != "Corp/acme=terraform-provider-acme" || got[1] != binaries[1] {
		t.Error(got, err)
	}
	if got, err := addressed(binaries[:1], nil); err != nil || got[0] != "hashicorp/acme=terraform-provider-acme" {
		t.Error(got, err)
	}
	t.Setenv("TFCK_CACHE_DIR", t.TempDir())
	for args, want := range map[string]string{
		"q.md --provider-bin fixture":                         "needs the source address",
		"q.md --provider-bin terraform-provider-x --offline":  "--offline forbids",
		"q.md --provider-bin terraform-provider-x":            "cannot read the schema",
		"q.md --provider acme/acme@1.0.0 --offline":           "not cached",
		"q.md --provider acme/acme@one --offline":             "needs a source address and a version",
		"q.md --provider a/b/c/d@1.0.0 --offline":             "needs a source address and a version",
		". --provider acme/acme@1.0.0":                        "A configuration has a lockfile",
		"--provider acme/acme@1.0.0 --offline":                "not cached",
		"q.md --provider acme/acme --offline":                 "needs an exact version",
		"q.md --provider acme/acme --provider-validation rpc": "can be checked, but not",
	} {
		if code, _, stderr := runAt(t, args); code != 2 || !strings.Contains(stderr, want) {
			t.Errorf("%s: %d %s", args, code, stderr)
		}
	}
	fixture := os.Getenv("TFCK_TEST_FIXTURE")
	if fixture == "" {
		t.Skip("set TFCK_TEST_FIXTURE to read the schema of an executable")
	}
	if code, out, stderr := runAt(t, "q.md --provider-bin hashicorp/fixture="+fixture); code != 1 || stderr != "" || !strings.Contains(out, "q.md:2:31 error [TFCK-V001]") {
		t.Error(code, out, stderr)
	}
}
