package analysis

import "testing"

func TestLanguageOptInRules(t *testing.T) {
	languageSchemaLayouts(t, map[string]string{"TFCK_UNPINNED": "warning", "TFCK_LEGACY": "warning", "TFCK_LOCK": "warning", "TFCK_UNTYPED": "off"}, []languageLayout{
		{"unpinned and legacy", map[string]string{
			"main.tf":       "terraform {\n  required_providers {\n    ex = { source = \"hashicorp/ex\" }\n    google = { source = \"hashicorp/google\", version = \"1.0\" }\n  }\n}\nmodule \"reg\" { source = \"a/b/c\" }\nmodule \"pinned\" {\n  source  = \"a/b/c\"\n  version = \"1.0.0\"\n}\nmodule \"git\" { source = \"git::https://example.com/x.git\" }\nmodule \"ssh\" { source = \"git@github.com:a/b.git\" }\nmodule \"gh\" { source = \"github.com/a/b\" }\nmodule \"bb\" { source = \"bitbucket.org/a/b?depth=1&ref=v1\" }\nmodule \"ref\" { source = \"git::https://example.com/x.git?ref=v1\" }\nmodule \"web\" { source = \"https://example.com/x.zip\" }\nmodule \"local\" { source = \"./child\" }\nresource \"ex_db\" \"a\" {}\nresource \"ex_db\" \"b\" {}\ndata \"google_thing\" \"g\" {}\nresource \"terraform_data\" \"t\" {}\ndata \"ex_db\" \"c\" {}\nephemeral \"random_password\" \"p\" {}\nvariable \"v\" { default = 1 }\nlocals {\n  list = [1, 2]\n  a    = local.list.0\n  b    = \"${local.list[0]}\"\n  c    = [for x in [local.list] : x][0].1\n  d    = lookup({}, \"a\")\n  e    = core::lookup({}, \"a\")\n  f    = lookup({}, \"a\", \"b\")\n  g    = lookup([{}, \"a\"]...)\n  h    = local.list[1]\n  i    = max(1, 2)\n}\n",
			"a.tf.json":     "{\"locals\":{\"z\":\"${local.list.0}\"}}",
			"child/main.tf": "locals { z = [1].0 }\n",
		}, []string{
			"TFCK_EXPRESSION 31 Error in function call",
			"TFCK_EXPRESSION 32 Error in function call",
			"TFCK_EXPRESSION 34 Error in function call",
			"TFCK_HIDDEN_ATTRIBUTE 33 Attribute \"a\" cannot exist on this object",
			"TFCK_LEGACY 28 Legacy index syntax -> [0]",
			"TFCK_LEGACY 29 This template contains only an expression -> local.list[0]",
			"TFCK_LEGACY 30 Legacy index syntax -> [1]",
			"TFCK_LEGACY 31 lookup without a default is deprecated; use an index",
			"TFCK_LEGACY 32 lookup without a default is deprecated; use an index",
			"TFCK_UNPINNED 12 This Git source has no ref, so init installs the default branch",
			"TFCK_UNPINNED 13 This Git source has no ref, so init installs the default branch",
			"TFCK_UNPINNED 14 This Git source has no ref, so init installs the default branch",
			"TFCK_UNPINNED 23 No version constraint for provider hashicorp/ex [a version in required_providers]",
			"TFCK_UNPINNED 24 No version constraint for provider hashicorp/random [a version in required_providers]",
			"TFCK_UNPINNED 7 This registry module has no version, so init installs the latest one",
		}},
		{"one platform hash", map[string]string{
			"main.tf":             "terraform {\n  required_providers {\n    ex = { source = \"hashicorp/ex\", version = \"~> 1.0\" }\n  }\n}\n",
			".terraform.lock.hcl": "provider \"registry.terraform.io/hashicorp/a\" {\n  version = \"1.0.0\"\n  hashes  = [\"h1:abc=\"]\n}\nprovider \"registry.terraform.io/hashicorp/b\" {\n  version = \"1.0.0\"\n  hashes  = [\"h1:abc=\", \"zh:def\"]\n}\nprovider \"registry.terraform.io/hashicorp/c\" {\n  version = \"1.0.0\"\n  hashes  = [\"zh:def\"]\n}\nprovider \"registry.terraform.io/hashicorp/d\" {\n  version = \"1.0.0\"\n}\nprovider \"registry.terraform.io/hashicorp/e\" {\n  version = \"1.0.0\"\n  hashes  = [1]\n}\nprovider \"registry.terraform.io/hashicorp/f\" {\n  version = \"1.0.0\"\n  hashes  = \"h1:x\"\n}\nprovider {\n  hashes = [\"h1:abc=\"]\n}\nother \"x\" {\n  hashes = [\"h1:abc=\"]\n}\n",
		}, []string{
			".terraform.lock.hcl TFCK_LOCK 3 The lockfile has the hash of registry.terraform.io/hashicorp/a for one platform only, so terraform init fails on others -> terraform providers lock -platform=linux_amd64 -platform=darwin_arm64",
		}},
		{"broken lockfile", map[string]string{
			"main.tf":             "terraform {\n  required_providers {\n    ex = { source = \"hashicorp/ex\", version = \"~> 1.0\" }\n  }\n}\n",
			".terraform.lock.hcl": "provider \"x\" {\n",
		}, nil},
	})
}
