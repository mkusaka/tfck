package analysis

import (
	"testing"
)

func TestLanguageRepository(t *testing.T) {
	backend := func(kind, body string) string {
		return "terraform {\n  backend \"" + kind + "\" {\n" + body + "\n  }\n}\n"
	}
	state := func(name, config string) string {
		return "data \"terraform_remote_state\" \"" + name + "\" {\n  backend = \"s3\"\n  config = {\n" + config + "\n  }\n}\n"
	}
	const producer = "bucket = \"b\"\nkey = \"k\""
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"same state", map[string]string{"a/main.tf": backend("s3", producer), "b/main.tf": backend("s3", "bucket = \"b\"\nkey = \"/k/\"")}, []string{
			"b/main.tf TFCK_BACKEND 2 This root and a use the same state, so applying one plans to destroy the objects of the other",
		}},
		{"another key", map[string]string{"a/main.tf": backend("s3", producer), "b/main.tf": backend("s3", "bucket = \"b\"\nkey = \"k2\"")}, nil},
		{"optional setting separates states", map[string]string{"a/main.tf": backend("s3", producer), "b/main.tf": backend("s3", producer+"\nworkspace_key_prefix = \"w\"")}, nil},
		{"unknown setting", map[string]string{"a/main.tf": backend("s3", "bucket = var.b\nkey = \"k\""), "b/main.tf": backend("s3", "bucket = var.b\nkey = \"k\"")}, nil},
		{"required setting left out", map[string]string{"a/main.tf": backend("s3", "bucket = \"b\""), "b/main.tf": backend("s3", "bucket = \"b\"")}, nil},
		{"setting of another type", map[string]string{"a/main.tf": backend("s3", "bucket = \"b\"\nkey = 1"), "b/main.tf": backend("s3", "bucket = \"b\"\nkey = 1")}, nil},
		{"null setting", map[string]string{"a/main.tf": backend("s3", "bucket = null\nkey = \"k\""), "b/main.tf": backend("s3", "bucket = null\nkey = \"k\"")}, nil},
		{"unknown backend kind", map[string]string{"a/main.tf": backend("local", "path = \"s\""), "b/main.tf": backend("local", "path = \"s\"")}, nil},
		{"outputs of the producer", map[string]string{"a/main.tf": backend("s3", producer) + "output \"id\" { value = 1 }\n",
			"b/main.tf": state("a", producer) + "locals {\n  ok = data.terraform_remote_state.a.outputs.id\n  typo = data.terraform_remote_state.a.outputs.idd\n}\noutput \"o\" {\n  value = [data.terraform_remote_state.a.outputs.nope, data.terraform_remote_state.a.outputs, data.terraform_remote_state.a.backend]\n}\n"}, []string{
			"b/main.tf TFCK_BACKEND 10 The root a that writes this state has no output idd -> id",
			"b/main.tf TFCK_BACKEND 13 The root a that writes this state has no output nope",
		}},
		{"defaults may supply the output", map[string]string{"a/main.tf": backend("s3", producer), "b/main.tf": "data \"terraform_remote_state\" \"a\" {\n  backend = \"s3\"\n  config = { bucket = \"b\", key = \"k\" }\n  defaults = {}\n}\nlocals { x = data.terraform_remote_state.a.outputs.id }\n"}, nil},
		{"unknown producer", map[string]string{"a/main.tf": backend("s3", producer), "b/main.tf": state("a", "bucket = \"other\"\nkey = \"k\"") + "locals { x = data.terraform_remote_state.a.outputs.id }\n" + state("v", "bucket = var.b\nkey = \"k\"") + "variable \"b\" { type = string }\nlocals { y = data.terraform_remote_state.v.outputs.id }\ndata \"terraform_remote_state\" \"n\" {\n  backend = null\n  config = {}\n}\ndata \"terraform_remote_state\" \"s\" {\n  backend = \"s3\"\n  config = \"x\"\n}\ndata \"terraform_remote_state\" \"e\" { backend = \"s3\" }\n"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := CheckRepository(t.Context(), languageTree(t, tc.files), []string{"a", "b"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			languageCompare(t, r, tc.want)
		})
	}
}
