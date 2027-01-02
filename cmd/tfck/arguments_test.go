package main

import (
	"bytes"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestUsageErrors(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{"main.tf": "locals {}\n"})
	t.Chdir(root)
	const rpc = "RPC requires explicit"
	for args, want := range map[string]string{
		"init a b":                          "give one directory",
		"schema a b":                        "give one directory",
		"schema -x":                         "not defined: -x\nSee",
		"init --bogus":                      "not defined: -bogus",
		"init --provider-source -x":         "not defined: -x\nSee",
		"init . --base HEAD":                "--base needs --provider-source",
		"debug a b":                         "give one expression",
		"debug --root . a b":                "give one expression",
		"debug --bogus":                     "not defined: -bogus",
		"debug . --format xml":              "--format accepts text, json",
		"debug --profile other":             "--profile accepts",
		"debug --mode other":                "--mode accepts",
		"debug --fail-on never":             "--fail-on accepts",
		"type":                              "needs an expression",
		"explain":                           "needs an expression",
		"debug --provider-validation other": "--provider-validation accepts",
		"debug --provider-bin x":            rpc,
		"debug --provider-validation rpc --offline": rpc,
		"lsp dir":             "LSP uses document URIs",
		"constraints":         "Expected resource.attribute",
		"constraints nodot":   "Expected resource.attribute",
		"constraints .b":      "Expected resource.attribute",
		"constraints a.":      "Expected resource.attribute",
		"debug --schema none": "Cannot load schema or catalog",

		"affected":                          "Usage: tfck affected",
		"affected --base HEAD extra --x":    "Usage: tfck affected",
		"affected . --base HEAD more":       "Usage: tfck affected",
		"affected --base HEAD --format xml": "Usage: tfck affected",

		"-p a -k b":                           "give one of",
		"main.tf:1:1 main.tf:1:2":             "one position",
		"--level debug":                       "--level accepts info, warn, error",
		"--format=":                           "--format accepts",
		"--mode other":                        "--mode accepts",
		"--profile other":                     "--profile accepts",
		"--fail-on never":                     "--fail-on accepts",
		"--strictness relaxed":                "--strictness applies to -p",
		"-p a --strictness other":             "--strictness accepts",
		"--fix --delete":                      "one after the other",
		"--complete x -p a":                   "--complete takes",
		"--complete x -k a":                   "--complete takes",
		"--complete x . .":                    "--complete takes",
		"--complete x --fix":                  "--complete takes",
		"--complete x . main.tf:1:1":          "--complete takes",
		"--rewrite b":                         "--rewrite needs a pattern",
		"--rename b":                          "needs -p, -k",
		"--delete":                            "needs -p, -k",
		"--move b":                            "--move needs the one path",
		"--move b . .":                        "--move needs the one path",
		"--move b . -k a":                     "--move needs the one path",
		"--dry-run":                           "--dry-run needs",
		"--unsafe":                            "--unsafe needs --fix",
		"--unsafe -p a --delete":              "--unsafe needs --fix",
		"--fix --dry-run --format sarif":      "printed as text or json",
		"-p a --delete --format github":       "printed as text or json",
		"--provider-bin x":                    rpc,
		"--provider-validation rpc --offline": rpc,
		"--suppress none":                     "Invalid suppression file",
		"--schema none":                       "Cannot load schema or catalog",
		"none":                                "no such file or directory",
		"**/*.nothing":                        "no Terraform configuration",
		"x/[":                                 "missing ]",
		"--var-file v main.tf":                "--var-file needs the directory",
	} {
		var out, stderr bytes.Buffer
		if code := run(strings.Fields(args), &out, &stderr); code != 2 || out.Len() != 0 || !strings.Contains(stderr.String(), want) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", args, code, out.String(), stderr.String())
		}
	}
	for args, want := range map[string]string{
		"docs --help": docsUsage,
		"docs -h":     docsUsage,
		"help":        usage,
		"help docs":   usage,
		"debug -h":    usage,
		"version":     "tfck " + version,
		"--version":   "tfck " + version,
	} {
		var out, stderr bytes.Buffer
		if code := run(strings.Fields(args), &out, &stderr); code != 0 || out.String() != want+"\n" || stderr.Len() != 0 {
			t.Errorf("%s: exit %d, stdout %.80q, stderr %q", args, code, out.String(), stderr.String())
		}
	}
}

func TestRequestSelection(t *testing.T) {
	for args, check := range map[string]func(*request) bool{
		"": func(r *request) bool {
			return r.selected.All && !r.limited && r.level == "warn" && r.action == ""
		},
		"--level error": func(r *request) bool { return r.level == "error" },
		"a -k variable b": func(r *request) bool {
			return r.limited && r.level == "info" && slices.Equal(r.places, []string{"a", "b"})
		},
		"-p a --strictness relaxed":                  func(r *request) bool { return r.selected.Pattern.Exact },
		"-p a --strictness smart":                    func(r *request) bool { return !r.selected.Pattern.Exact },
		"-p a --level warn":                          func(r *request) bool { return r.level == "warn" },
		"--pattern a -r b":                           func(r *request) bool { return r.action == "rewrite" },
		"--fix --dry-run --unsafe":                   func(r *request) bool { return r.action == "fix" },
		"--fix=false --delete=false":                 func(r *request) bool { return r.action == "" },
		"--fix --format json":                        func(r *request) bool { return r.action == "fix" },
		"--format sarif":                             func(r *request) bool { return r.format == "sarif" },
		"--complete x main.tf:1:2":                   func(r *request) bool { return r.complete && r.position != "" },
		"--complete= a":                              func(r *request) bool { return r.complete },
		"--move b a --format json":                   func(r *request) bool { return r.action == "move" },
		"main.tf:3 --rename b":                       func(r *request) bool { return r.selected.Line == 3 && r.selected.Column == 1 },
		"--provider-validation rpc --provider-bin x": func(r *request) bool { return len(r.binaries) == 1 },
	} {
		r, err := parseRequest(strings.Fields(args))
		if err != nil || !check(r) {
			t.Errorf("%q: %v %+v", args, err, r)
		}
	}
}

func TestPlaces(t *testing.T) {
	cwd := filepath.FromSlash("/w")
	abs := filepath.ToSlash(filepath.VolumeName(cwd))
	for _, c := range []struct {
		pattern, match, miss string // space-separated paths below the root
	}{
		{"m/*", "w/m/a w/m/a/b.tf", "w/m w/n/a w/mm/a"},
		{"m/**/x", "w/m/x w/m/a/b/x", "w/m/ax w/x"},
		{"m/a?", "w/m/ab", "w/m/a w/m/a/ w/m/abc"},
		{"m/[ab]1", "w/m/a1 w/m/b1", "w/m/c1 w/m/11"},
		{"m/[!ab]1", "w/m/c1", "w/m/a1 w/m/b1"},
		{"m/{a,b}", "w/m/a w/m/b", "w/m/c w/m/a,b"},
		{"{a,b},c", "w/a,c w/b,c", "w/a w/c"},
		{"m.d/*.tf", "w/m.d/a.tf", "w/mxd/a.tf w/m.d/a.tfx"},
		{"/q/r*", "q/r1", "w/q/r1"},
		{"*", "w/a", "v/a"},
	} {
		text := c.pattern
		if strings.HasPrefix(text, "/") {
			text = abs + text
		}
		glob, err := globPattern(cwd, filepath.FromSlash(text))
		if err != nil {
			t.Fatal(c.pattern, err)
		}
		p := place{glob: glob}
		for path := range strings.FieldsSeq(c.match) {
			if !p.covers(filepath.FromSlash(abs + "/" + path)) {
				t.Error(c.pattern, "misses", path)
			}
		}
		for path := range strings.FieldsSeq(c.miss) {
			if p.covers(filepath.FromSlash(abs + "/" + path)) {
				t.Error(c.pattern, "matches", path)
			}
		}
	}
	for _, bad := range []string{"[", "a[]", "{a", "a}"} {
		if _, err := globPattern(cwd, bad); err == nil {
			t.Error("accepted", bad)
		}
	}

	dir := place{path: filepath.FromSlash("/w/m"), isDir: true}
	file := place{path: filepath.FromSlash("/w/m/a.tf")}
	if !dir.covers(dir.path) || !dir.covers(file.path) || dir.covers(filepath.FromSlash("/w/mm")) || !file.covers(file.path) || file.covers(dir.path) {
		t.Error("covers")
	}
	if !(place{path: filepath.FromSlash("/"), isDir: true}).covers(file.path) {
		t.Error("the root covers all")
	}
}

// What places name, and what is analyzed for them.
func TestAreaModules(t *testing.T) {
	repo := t.TempDir()
	fixFixture(t, repo, map[string]string{
		".git/HEAD":            "",
		"envs/prod/main.tf":    "module \"app\" { source = \"../../modules/app\" }\n",
		"envs/dev/main.tf":     "locals {}\n",
		"modules/app/main.tf":  "module \"net\" { source = \"../../.hidden/net\" }\n",
		".hidden/net/main.tf":  "locals {}\n",
		"modules/app/x/y.txt":  "",
		"modules/app/x/v.json": "{}",
	})
	repo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	rel := func(dirs []string) string {
		var out []string
		for _, dir := range dirs {
			r, _ := filepath.Rel(repo, dir)
			out = append(out, filepath.ToSlash(r))
		}
		return strings.Join(out, " ")
	}
	t.Chdir(repo)
	for _, c := range []struct{ args, modules, roots string }{
		{"", ".hidden/net envs/dev envs/prod modules/app", "envs/dev envs/prod"},
		{"modules/app", "modules/app", "envs/prod modules/app"},
		{"modules/app/main.tf", "modules/app", "envs/prod modules/app"},
		{"modules/app/x/v.json", "modules/app", "envs/prod modules/app"},
		{"envs/*/main.tf", "envs/dev envs/prod", "envs/dev envs/prod"},
		{".hidden/net", ".hidden/net", ".hidden/net envs/prod"},
		{"modules", "modules/app", "envs/prod"},
		{"envs/dev modules/app", "envs/dev modules/app", "envs/dev envs/prod modules/app"},
	} {
		a, err := newArea(strings.Fields(c.args), "")
		if err != nil {
			t.Fatal(c.args, err)
		}
		if got := rel(a.modules()); got != c.modules || a.top != repo {
			t.Errorf("%q: modules %q below %s", c.args, got, a.top)
		}
		if got := rel(a.roots(a.modules())); got != c.roots {
			t.Errorf("%q: roots %q, want %q", c.args, got, c.roots)
		}
	}
	// The repository is found from a directory inside it, and from a position.
	t.Chdir(filepath.Join(repo, "envs", "dev"))
	for _, args := range []string{"", "../prod"} {
		a, err := newArea(strings.Fields(args), "")
		if err != nil || a.top != repo {
			t.Fatal(args, err, a)
		}
	}
	if a, err := newArea(nil, ""); err != nil || a.display(filepath.Join(repo, "envs", "prod", "main.tf")) != "../prod/main.tf" {
		t.Fatal(err)
	}
}
