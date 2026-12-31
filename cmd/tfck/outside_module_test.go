package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestOutsideModuleCommands(t *testing.T) {
	root := filepath.Join(t.TempDir(), "envs", "prod")
	const source = `locals { sample = { name = "fixture" } }
output "bad" { value = local.sample.nmae }
output "ok" { value = path.module }
output "private" { value = sensitive("fixture-secret") }
`
	fixFixture(t, root, map[string]string{
		"main.tf":                        `module "child" { source = "../../modules/child #1" }`,
		"../../modules/child #1/main.tf": source,
	})
	const file = "../../modules/child #1/main.tf"
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"diagnose", root, "--format", "json"}, `"file":"` + file + `"`},
		{[]string{"diagnose", root, "--format", "sarif"}, `"uri":"../../modules/child%20%231/main.tf"`},
		{[]string{"debug", root}, `"file":"` + file + `"`},
		{[]string{"explain", "module.child.ok", "--root", root}, `"file":"` + file + `"`},
	} {
		var out, stderr bytes.Buffer
		if code := run(append(test.args, "--offline"), &out, &stderr); code != 1 || stderr.Len() > 0 || !json.Valid(out.Bytes()) || !strings.Contains(out.String(), test.want) || strings.Contains(out.String(), root) || strings.Contains(out.String(), "fixture-secret") {
			t.Fatalf("%s exit %d: %s %s", test.args[0], code, out.String(), stderr.String())
		}
	}
	for _, flags := range [][]string{nil, {"--write", "--unsafe"}} {
		if code, out, stderr := fixOutput(root, flags...); code != 0 || out != "" || !strings.Contains(stderr, file+":2:") || !strings.Contains(stderr, "outside the analysis root") || !strings.Contains(stderr, `use "../../modules/child #1" (relative to that root) as the root for tfck fix`) || strings.Contains(stderr, root) {
			t.Fatalf("fix exit %d: %s %s", code, out, stderr)
		}
	}
	fixFixture(t, root, map[string]string{"local.tf": `locals { sample = { name = "fixture" } }
output "local" { value = local.sample.nmae }`})
	if code, out, stderr := fixOutput(root, "--write", "--format", "json"); code != 0 || !strings.Contains(out, `"file":"local.tf"`) || !strings.Contains(stderr, "outside the analysis root") {
		t.Fatalf("fix exit %d: %s %s", code, out, stderr)
	}
	if got := fixRead(t, root, "local.tf"); !strings.Contains(got, "local.sample.name") {
		t.Fatal("in-root edit was dropped")
	}
	if fixRead(t, root, file) != source {
		t.Fatal("fixed source outside the root")
	}
}
