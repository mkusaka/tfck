package analysis

import "testing"

func TestLanguageProviderRules(t *testing.T) {
	languageSchemaLayouts(t, nil, []languageLayout{
		{"provider configuration", map[string]string{
			"main.tf":      "terraform {\n  required_providers {\n    ex = { source = \"hashicorp/ex\", version = \"~> 1.0\" }\n  }\n}\nprovider \"ex\" {}\nprovider \"ex\" {\n  alias  = \"empty\"\n}\nprovider \"ex\" {\n  alias   = \"bad\"\n  retries = \"many\"\n  nope    = 1\n  auth {}\n}\nprovider \"ex\" {\n  alias  = \"a b\"\n  region = \"x\"\n}\nprovider \"other\" { x = 1 }\n",
			"main.tf.json": "{\"provider\":{\"ex\":{\"alias\":\"j\",\"auth\":{\"token\":\"t\"}}}}",
		}, []string{
			"TFCK-V001 13 Unsupported provider argument or block nope. [auth, region, retries]",
			"TFCK-V002 14 Required provider argument or block is missing (auth.token). [required string]",
			"TFCK-V006 12 Value cannot be converted to the provider's declared type (retries). [number]",
			"TFCK_META 17 Invalid provider alias name",
			"TFCK_PROVIDER 17 Invalid provider configuration alias [constant provider alias identifier]",
		}},
		{"provider aliases", map[string]string{
			"main.tf":       "terraform {\n  required_providers {\n    ex = { source = \"hashicorp/ex\", version = \"~> 1.0\" }\n  }\n}\nprovider \"ex\" { alias = \"east\" }\nresource \"ex_db\" \"a\" { provider = ex.east }\nresource \"ex_db\" \"b\" { provider = ex.west }\nresource \"ex_db\" \"c\" { provider = ex }\ndata \"ex_db\" \"d\" { provider = ex.north }\nmodule \"m\" {\n  source    = \"./child\"\n  providers = { ex.in = ex.south }\n}\nmodule \"n\" { source = \"./child\" }\n",
			"child/main.tf": "terraform {\n  required_providers {\n    ex = { source = \"hashicorp/ex\", configuration_aliases = [ex.in] }\n  }\n}\nresource \"ex_db\" \"x\" { provider = ex.in }\n",
		}, []string{
			"TFCK_PROVIDER 10 No provider configuration ex.north in this module [ex.east]",
			"TFCK_PROVIDER 13 No provider configuration ex.south in this module [ex.east]",
			"TFCK_PROVIDER 15 The module requires a provider configuration ex.in [providers = { ex.in = ... }]",
			"TFCK_PROVIDER 8 No provider configuration ex.west in this module [ex.east]",
		}},
		{"invalid alias stops the reference check", map[string]string{
			"main.tf": "terraform {\n  required_providers {\n    ex = { source = \"hashicorp/ex\", version = \"~> 1.0\" }\n  }\n}\nprovider \"ex\" { alias = \"a b\" }\nresource \"ex_db\" \"a\" { provider = ex.west }\n",
		}, []string{
			"TFCK_META 6 Invalid provider alias name",
			"TFCK_PROVIDER 6 Invalid provider configuration alias [constant provider alias identifier]",
		}},
		{"provider functions", map[string]string{
			"main.tf": "terraform {\n  required_providers {\n    ex = { source = \"hashicorp/ex\", version = \"~> 1.0\" }\n  }\n}\nlocals {\n  ok      = provider::ex::join(\"a\", \"b\")\n  typo    = provider::ex::jion(\"a\", \"b\")\n  few     = provider::ex::join(\"a\")\n  most    = provider::ex::join(\"a\", \"b\", \"c\")\n  vararg  = provider::ex::many()\n  spread  = provider::ex::join([\"a\", \"b\", \"c\"]...)\n  tried   = try(provider::ex::nope(), \"x\")\n  other   = provider::zz::nope()\n  unknown = provider::ex::zzzzzzzz()\n}\n",
		}, []string{
			"TFCK_EXPRESSION 14 Call to unknown function",
			"TFCK_FUNCTION 10 Too many function arguments [2 arguments]",
			"TFCK_FUNCTION 11 Not enough function arguments [at least 1 arguments]",
			"TFCK_FUNCTION 12 Too many function arguments [2 arguments]",
			"TFCK_FUNCTION 15 Unknown provider function zzzzzzzz [join, many]",
			"TFCK_FUNCTION 8 Unknown provider function jion -> join [join, many]",
			"TFCK_FUNCTION 9 Not enough function arguments [2 arguments]",
		}},
		{"missing types", map[string]string{
			"main.tf": "terraform {\n  required_providers {\n    ex = { source = \"hashicorp/ex\", version = \"~> 1.0\" }\n  }\n}\nresource \"ex_dbb\" \"a\" {}\ndata \"ex_dbb\" \"a\" {}\nresource \"exx_db\" \"a\" {}\ndata \"ex1_db\" \"a\" {}\nresource \"zzzz_db\" \"a\" {}\nresource \"exx_nothing\" \"a\" {}\n",
		}, []string{
			"TFCK-V013 6 The provider has no such resource type -> ex_db",
			"TFCK-V013 7 The provider has no such data source -> ex_db",
			"TFCK-V013 8 There is no provider exx here, and ex has this type -> ex_db",
			"TFCK-V013 9 There is no provider ex1 here, and ex has this type -> ex_db",
		}},
		{"lockfile versions", map[string]string{
			"main.tf":             "terraform {\n  required_providers {\n    ex = { source = \"hashicorp/ex\", version = \"~> 1.0\" }\n  }\n}\nmodule \"m\" { source = \"./child\" }\nmodule \"n\" { source = \"./child\" }\n",
			"child/main.tf":       "terraform {\n  required_providers {\n    ex = { source = \"hashicorp/ex\", version = \">= 2.0\" }\n  }\n}\n",
			".terraform.lock.hcl": "provider \"registry.terraform.io/hashicorp/ex\" {\n  version = \"1.5.0\"\n  hashes  = [\"h1:abc=\"]\n}\n",
		}, []string{
			".terraform.lock.hcl TFCK_LOCK 3 The lockfile has the hash of registry.terraform.io/hashicorp/ex for one platform only, so terraform init fails on others -> terraform providers lock -platform=linux_amd64 -platform=darwin_arm64",
			"child/main.tf TFCK_VERSION 3 The lockfile selects a version of hashicorp/ex that this constraint does not allow. Run terraform init -upgrade. [>= 2.0]",
		}},
		{"constraints without a common version", map[string]string{
			"main.tf":       "terraform {\n  required_providers {\n    ex = { source = \"hashicorp/ex\", version = \"~> 1.0\" }\n  }\n}\nmodule \"m\" { source = \"./child\" }\n",
			"child/main.tf": "terraform {\n  required_providers {\n    ex = { source = \"hashicorp/ex\", version = \">= 2.0\" }\n  }\n}\n",
		}, []string{
			"child/main.tf TFCK_VERSION 3 No version of hashicorp/ex satisfies every module [~> 1.0]",
		}},
		{"later requirement names the one it conflicts with", map[string]string{
			"main.tf":   "terraform {\n  required_providers {\n    ex = { source = \"hashicorp/ex\", version = \"~> 1.0\" }\n  }\n}\nmodule \"a\" { source = \"./a\" }\nmodule \"b\" { source = \"./b\" }\n",
			"a/main.tf": "terraform {\n  required_providers {\n    ex = { source = \"hashicorp/ex\", version = \"< 1.5\" }\n  }\n}\n",
			"b/main.tf": "terraform {\n  required_providers {\n    ex = { source = \"hashicorp/ex\", version = \">= 1.6\" }\n  }\n}\n",
		}, []string{
			"b/main.tf TFCK_VERSION 3 No version of hashicorp/ex satisfies every module [< 1.5]",
		}},
		{"actions", map[string]string{
			"main.tf": "terraform {\n  required_providers {\n    ex = { source = \"hashicorp/ex\", version = \"~> 1.0\" }\n  }\n}\naction \"ex_run\" \"a\" {\n  config {\n    arg = \"x\"\n    step {\n      n = \"y\"\n    }\n    bad = 1\n  }\n}\naction \"ex_nope\" \"b\" {}\naction \"ex_run\" \"c\" { count = 2 }\nresource \"ex_db\" \"r\" {\n  for_each = toset([\"k\"])\n  lifecycle {\n    action_trigger {\n      events  = [after_create]\n      actions = [action.ex_run.c[0], action.ex_run.c[2], action.ex_run.c[\"x\"], action.ex_run.c, action.ex_run.a[each.key]]\n    }\n  }\n}\n",
		}, []string{
			"TFCK-V001 12 Unsupported provider argument or block bad. [arg, step]",
			"TFCK-V002 16 Required provider argument or block is missing (arg). [required number]",
			"TFCK-V006 10 Value cannot be converted to the provider's declared type (step.n). [number]",
			"TFCK-V006 8 Value cannot be converted to the provider's declared type (arg). [number]",
			"TFCK-V013 15 The provider has no such action type",
			"TFCK_REFERENCE 22 Action instance does not exist [existing instance with matching count or for_each keys]",
			"TFCK_REFERENCE 22 Action instance does not exist [existing instance with matching count or for_each keys]",
			"TFCK_REFERENCE 22 Action instance does not exist [existing instance with matching count or for_each keys]",
			"TFCK_REFERENCE 22 Action instance does not exist [existing instance with matching count or for_each keys]",
		}},
		{"json action", map[string]string{
			"main.tf":   "terraform {\n  required_providers {\n    ex = { source = \"hashicorp/ex\", version = \"~> 1.0\" }\n  }\n}\n",
			"a.tf.json": "{\"action\":{\"ex_run\":{\"a\":{\"config\":{\"arg\":\"x\",\"step\":[{\"n\":\"y\"}],\"bad\":1}},\"d\":{\"config\":{\"arg\":1,\"dynamic\":{\"step\":{}}}}}}}",
		}, []string{
			"a.tf.json TFCK-V001 1 Unsupported provider argument or block bad. [arg, step]",
			"a.tf.json TFCK-V006 1 Value cannot be converted to the provider's declared type (arg). [number]",
			"a.tf.json TFCK-V006 1 Value cannot be converted to the provider's declared type (step.n). [number]",
		}},
	})
}
