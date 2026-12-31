package lsp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// workspaceFixture writes files and returns a view with nothing open.
func workspaceFixture(t *testing.T, files map[string]string) (string, *project) {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		path := filepath.Join(root, name)
		if os.MkdirAll(filepath.Dir(path), 0700) != nil || os.WriteFile(path, []byte(text), 0600) != nil {
			t.Fatal("cannot write", name)
		}
	}
	return root, projects{}.project(t.Context(), []string{root})
}

// changed applies a workspace edit to the files.
func changed(t *testing.T, root string, files map[string]string, edit any) map[string]string {
	t.Helper()
	out := map[string]string{}
	if edit == nil {
		return out
	}
	b, err := json.Marshal(edit)
	if err != nil {
		t.Fatal(err)
	}
	var changes struct {
		Changes map[string][]struct {
			Range   span
			NewText string
		}
	}
	if err := json.Unmarshal(b, &changes); err != nil {
		t.Fatal(err)
	}
	for uri, edits := range changes.Changes {
		rel, err := filepath.Rel(root, localURIPath(uri))
		if err != nil {
			t.Fatal(err)
		}
		rel = filepath.ToSlash(rel)
		doc := newDocument(files[rel])
		slices.SortFunc(edits, func(a, b struct {
			Range   span
			NewText string
		}) int {
			x, _ := doc.offset(a.Range.Start, true)
			y, _ := doc.offset(b.Range.Start, true)
			return y - x
		})
		text := doc.text
		for _, e := range edits {
			a, _ := doc.offset(e.Range.Start, true)
			z, _ := doc.offset(e.Range.End, true)
			text = text[:a] + e.NewText + text[z:]
		}
		out[rel] = text
	}
	return out
}

var modulesFixture = map[string]string{
	"live/main.tf": `module "app" {
  source = "../modules/app"
  size   = 1
}
module "other" {
  source = "../modules/other"
  size   = 2
}
output "a" { value = module.app.url }
output "b" { value = [for x in [1] : module.app.url] }
output "c" { value = module.other.url }
`,
	"live/extra.tf.json":       `{"output":{"d":{"value":"${module.app.url}"}}}`,
	"modules/app/variables.tf": "variable \"size\" {\n  type        = number\n  description = \"How many.\"\n}\n",
	"modules/app/main.tf": `provider "aws" {
  alias = "east"
}
resource "aws_instance" "web" {
  provider = aws.east
  count    = var.size
  tags     = { n = count.index }
}
resource "aws_eip" "ip" { instance = aws_instance.web[0].id }
moved {
  from = aws_instance.old
  to   = aws_instance.web
}
locals { script = file("${path.module}/scripts/run.sh") }
output "url" { value = resource.aws_instance.web[0].id }
`,
	"modules/app/scripts/run.sh":        "echo\n",
	"modules/app/envs/prod.tfvars":      "size = 3\n",
	"modules/app/tests/app.tftest.hcl":  "variables {\n  size = 2\n}\nrun \"r\" {\n  assert {\n    condition = output.url != \"\" && aws_instance.web[0].id != \"\"\n    error_message = \"m\"\n  }\n}\n",
	"modules/other/main.tf":             "variable \"size\" { type = number }\noutput \"url\" { value = var.size }\n",
	"live/.terraform/modules/x/main.tf": "variable \"size\" {}\n",
}

func at(t *testing.T, p *project, root, file, marker string) params {
	t.Helper()
	dir, name := filepath.Split(file)
	idx := p.module(filepath.Join(root, dir)).files[name]
	if idx == nil {
		t.Fatal("no index for", file)
	}
	i := strings.Index(idx.text, marker)
	if i < 0 {
		t.Fatal("no", marker)
	}
	return params{Position: idx.pos(i + len(marker))}
}

func TestDefinitionsAcrossModules(t *testing.T) {
	root, p := workspaceFixture(t, modulesFixture)
	for _, tc := range []struct{ file, at, want string }{
		{"live/main.tf", "../modules/a", "modules/app/main.tf:0"},
		{"live/main.tf", "siz", "modules/app/variables.tf:0"},
		{"live/main.tf", "module.app.ur", "modules/app/main.tf:14"},
		{"live/main.tf", "module.ap", "live/main.tf:0"},
		{"live/extra.tf.json", "module.app.ur", "modules/app/main.tf:14"},
		{"modules/app/main.tf", "= aws.eas", "modules/app/main.tf:1"},
		{"modules/app/main.tf", "scripts/ru", "modules/app/scripts/run.sh:0"},
		{"modules/app/main.tf", "count.ind", "modules/app/main.tf:5"},
		{"modules/app/main.tf", "resource.aws_instance.we", "modules/app/main.tf:3"},
	} {
		dir, name := filepath.Split(tc.file)
		got, code := p.navigate("textDocument/definition", filepath.Join(root, dir), name, at(t, p, root, tc.file, tc.at))
		locations, ok := got.([]object)
		if code != 0 || !ok || len(locations) != 1 {
			t.Errorf("%s: %v", tc.at, got)
			continue
		}
		rel, _ := filepath.Rel(root, localURIPath(locations[0]["uri"].(string)))
		if where := filepath.ToSlash(rel) + ":" + strconv.Itoa(locations[0]["range"].(span).Start.Line); where != tc.want {
			t.Errorf("%s: got %s, want %s", tc.at, where, tc.want)
		}
	}
}

func TestRenameAcrossModules(t *testing.T) {
	for _, tc := range []struct {
		name, file, at, to string
		want               map[string][]string // Text that the changed files must contain.
		wantNot            string
	}{
		{"input", "modules/app/variables.tf", "\"siz", "replicas", map[string][]string{
			"modules/app/variables.tf": {`variable "replicas"`}, "modules/app/main.tf": {"var.replicas"}, "modules/app/envs/prod.tfvars": {"replicas = 3"},
			"modules/app/tests/app.tftest.hcl": {"replicas = 2"}, "live/main.tf": {"replicas   = 1", "size   = 2"},
		}, "moved {\n  from = var"},
		{"input at the call", "live/main.tf", "siz", "replicas", map[string][]string{
			"modules/app/variables.tf": {"replicas"}, "modules/app/main.tf": {"var.replicas"}, "modules/app/envs/prod.tfvars": {"replicas"}, "modules/app/tests/app.tftest.hcl": {"replicas"}, "live/main.tf": {"replicas   = 1"},
		}, ""},
		{"output", "modules/app/main.tf", "output \"ur", "address", map[string][]string{
			"modules/app/main.tf": {`output "address"`}, "live/main.tf": {"value = module.app.address", ": module.app.address]", "module.other.url"}, "live/extra.tf.json": {"${module.app.address}"}, "modules/app/tests/app.tftest.hcl": {"output.address"},
		}, ""},
		{"resource", "modules/app/main.tf", "\"aws_instance\" \"we", "server", map[string][]string{
			"modules/app/main.tf":              {`"aws_instance" "server"`, "aws_instance.server[0].id", "to   = aws_instance.web\n}", "from = aws_instance.web\n  to   = aws_instance.server\n}"},
			"modules/app/tests/app.tftest.hcl": {"aws_instance.server[0]"},
		}, ""},
		{"module call", "live/main.tf", "module \"ap", "service", map[string][]string{
			"live/main.tf": {`module "service"`, "module.service.url", "from = module.app\n  to   = module.service"}, "live/extra.tf.json": {"module.service.url"},
		}, ""},
		{"provider alias", "modules/app/main.tf", "alias = \"eas", "west", map[string][]string{"modules/app/main.tf": {`alias = "west"`, "provider = aws.west"}}, "from = provider"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, p := workspaceFixture(t, modulesFixture)
			q := at(t, p, root, tc.file, tc.at)
			q.NewName = tc.to
			dir, name := filepath.Split(tc.file)
			if r, code := p.navigate("textDocument/prepareRename", filepath.Join(root, dir), name, q); r == nil || code != 0 {
				t.Fatal("cannot rename", code)
			}
			got, code := p.navigate("textDocument/rename", filepath.Join(root, dir), name, q)
			if code != 0 {
				t.Fatal(code)
			}
			files := changed(t, root, modulesFixture, got)
			if len(files) != len(tc.want) {
				t.Errorf("changed %d files, want %d: %v", len(files), len(tc.want), files)
			}
			for name, parts := range tc.want {
				for _, part := range parts {
					if !strings.Contains(files[name], part) {
						t.Errorf("%s lacks %q:\n%s", name, part, files[name])
					}
				}
				if tc.wantNot != "" && strings.Contains(files[name], tc.wantNot) {
					t.Errorf("%s has %q", name, tc.wantNot)
				}
			}
		})
	}
}

func TestRenameFiles(t *testing.T) {
	for _, tc := range []struct {
		name, from, to string
		want           map[string]string
	}{
		{"module directory", "modules/app", "modules/service", map[string]string{"live/main.tf": `source = "../modules/service"`}},
		{"parent directory", "modules", "shared/modules", map[string]string{"live/main.tf": `source = "../shared/modules/app"`}},
		{"caller", "live", "envs/live", map[string]string{"live/main.tf": `source = "../../modules/app"`}},
		{"file that a function reads", "modules/app/scripts/run.sh", "modules/app/bin/start.sh", map[string]string{"modules/app/main.tf": `file("${path.module}/bin/start.sh")`}},
		{"configuration file", "live/main.tf", "live/calls.tf", nil},
		{"configuration file to another directory", "live/main.tf", "live/sub/main.tf", map[string]string{"live/main.tf": `source = "../../modules/app"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, p := workspaceFixture(t, modulesFixture)
			got := changed(t, root, modulesFixture, p.renameFiles([]fileChange{{OldURI: fileURI(filepath.Join(root, tc.from)), NewURI: fileURI(filepath.Join(root, tc.to))}}))
			if len(got) != len(tc.want) {
				t.Errorf("changed %v", got)
			}
			for name, part := range tc.want {
				if !strings.Contains(got[name], part) {
					t.Errorf("%s lacks %q:\n%s", name, part, got[name])
				}
			}
		})
	}
}

func TestEditorExtras(t *testing.T) {
	root, p := workspaceFixture(t, modulesFixture)
	live := filepath.Join(root, "live")
	hover, _ := p.hover(live, "main.tf", at(t, p, root, "live/main.tf", "siz")).(object)
	if hover == nil || !strings.Contains(hover["contents"].(object)["value"].(string), "var.size : number") || !strings.Contains(hover["contents"].(object)["value"].(string), "How many.") {
		t.Error("hover", hover)
	}
	if got := p.completeOutput(live, "main.tf", at(t, p, root, "live/main.tf", "module.app.u")); len(got) != 1 || got[0]["label"] != "url" {
		t.Error("completion", got)
	}
	if got := p.search("instance"); len(got) != 1 || got[0]["name"] != "aws_instance.web" {
		t.Error("search", got)
	}
	if got := p.links(live, "main.tf"); len(got) != 2 || !strings.HasSuffix(got[0]["target"].(string), "/modules/app/main.tf") {
		t.Error("links", got)
	}
	marks, _ := p.navigate("textDocument/documentHighlight", live, "main.tf", at(t, p, root, "live/main.tf", "module.app.ur"))
	if len(marks.([]object)) != 2 {
		t.Error("highlight", marks)
	}
	doc := newDocument("locals {\na=1\n  bcd = lookup({ x = 1 }, \"x\", )\n}\n")
	if got := format("main.tf", doc); len(got) != 1 || !strings.Contains(got[0]["newText"].(string), "  a   = 1\n") {
		t.Error("format", got)
	}
	help, _ := signature(doc, params{Position: doc.pos(strings.Index(doc.text, "\"x\", ") + 5)}).(object)
	if help == nil || help["activeParameter"] != 2 {
		t.Error("signature", help)
	}
	if format("main.tf", newDocument("locals {")) != nil {
		t.Error("formatted broken text")
	}
}
