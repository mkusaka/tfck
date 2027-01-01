package analysis

import "testing"

func TestLanguageStaticRules(t *testing.T) {
	languageTable(t, []languageCase{
		{"one suggestion list for two unsupported names", "output \"a\" {\n  valu = 1\n  descriptio = \"\"\n}\n", []string{
			"TFCK_ARGUMENT 2 Unsupported argument valu -> value [depends_on, deprecated, description, ephemeral, sensitive, type, value]",
			"TFCK_ARGUMENT 3 Unsupported argument descriptio -> description [depends_on, deprecated, description, ephemeral, sensitive, type, value]",
			"TFCK_REQUIRED 1 The argument \"value\" is required, but no definition was found.",
		}},
		{"unsupported block and argument", "variable \"a\" {\n  validaton {}\n  defaul = 1\n}\n", []string{
			"TFCK_ARGUMENT 3 Unsupported argument defaul -> default [const, default, deprecated, description, ephemeral, nullable, sensitive, type]",
			"TFCK_BLOCK 2 Unsupported block type validaton -> validation [validation]",
			"TFCK_UNTYPED 1 var.a has no type, so tfck and Terraform accept any value",
		}},
		{"unsupported JSON properties", "JSON{\"variable\":{\"a\":{\"defaul\":1,\"validaton\":{}}}}", []string{
			"main.tf.json TFCK_ARGUMENT 1 Unsupported argument or block type defaul -> default [const, default, deprecated, description, ephemeral, nullable, sensitive, type, ...]",
			"main.tf.json TFCK_ARGUMENT 1 Unsupported argument or block type validaton -> validation [const, default, deprecated, description, ephemeral, nullable, sensitive, type, ...]",
			"main.tf.json TFCK_UNTYPED 1 var.a has no type, so tfck and Terraform accept any value",
		}},
		{"nested blocks among arbitrary arguments", "terraform {\n  required_providers {\n    aws = \"5.0\"\n    first {}\n    second {}\n  }\n}\n", []string{
			"TFCK_BLOCK 4 Unsupported block type first",
			"TFCK_BLOCK 5 Unsupported block type second",
		}},
		{"reserved variable names", "variable \"source\" {}\nvariable \"version\" {}\nvariable \"providers\" {}\nvariable \"count\" {}\nvariable \"for_each\" {}\nvariable \"depends_on\" {}\nvariable \"lifecycle\" {}\nvariable \"locals\" {}\nvariable \"provider\" {}\nvariable \"_\" {}\nvariable \"sources\" {}\n", []string{
			"TFCK_NAME 1 Variable name is reserved in module calls",
			"TFCK_NAME 10 Variable name is reserved in module calls",
			"TFCK_NAME 2 Variable name is reserved in module calls",
			"TFCK_NAME 3 Variable name is reserved in module calls",
			"TFCK_NAME 4 Variable name is reserved in module calls",
			"TFCK_NAME 5 Variable name is reserved in module calls",
			"TFCK_NAME 6 Variable name is reserved in module calls",
			"TFCK_NAME 7 Variable name is reserved in module calls",
			"TFCK_NAME 8 Variable name is reserved in module calls",
			"TFCK_NAME 9 Variable name is reserved in module calls",
			"TFCK_UNTYPED 1 var.source has no type, so tfck and Terraform accept any value",
			"TFCK_UNTYPED 10 var._ has no type, so tfck and Terraform accept any value",
			"TFCK_UNTYPED 11 var.sources has no type, so tfck and Terraform accept any value",
			"TFCK_UNTYPED 2 var.version has no type, so tfck and Terraform accept any value",
			"TFCK_UNTYPED 3 var.providers has no type, so tfck and Terraform accept any value",
			"TFCK_UNTYPED 4 var.count has no type, so tfck and Terraform accept any value",
			"TFCK_UNTYPED 5 var.for_each has no type, so tfck and Terraform accept any value",
			"TFCK_UNTYPED 6 var.depends_on has no type, so tfck and Terraform accept any value",
			"TFCK_UNTYPED 7 var.lifecycle has no type, so tfck and Terraform accept any value",
			"TFCK_UNTYPED 8 var.locals has no type, so tfck and Terraform accept any value",
			"TFCK_UNTYPED 9 var.provider has no type, so tfck and Terraform accept any value",
		}},
		{"root output deprecated", "output \"a\" {\n  value = 1\n  deprecated = \"x\"\n}\n", []string{
			"TFCK_META 3 Root outputs cannot be deprecated",
		}},
		{"language keyword", "terraform {\n  language = TF2021\n}\n", nil},
		{"language string", "terraform {\n  language = \"TF2021\"\n}\n", []string{
			"TFCK_META 2 language requires a bare edition keyword",
		}},
		{"import needs one of id and identity", "resource \"terraform_data\" \"a\" {}\nimport {\n  to = terraform_data.a\n}\nimport {\n  to = terraform_data.b\n  id = \"x\"\n  identity = { id = \"x\" }\n}\n", []string{
			"TFCK_IMPORT 2 Import requires either id or identity, but not both [exactly one of id or identity]",
			"TFCK_IMPORT 8 Import requires either id or identity, but not both [exactly one of id or identity]",
			"TFCK_META 8 Import cannot use both id and identity",
			"TFCK_REQUIRED 2 Import requires id or identity",
		}},
		{"cloud block references", "variable \"a\" { default = \"x\" }\nterraform {\n  cloud {\n    organization = var.a\n    workspaces {\n      name = var.a\n      tags = [\"a\"]\n    }\n  }\n}\n", []string{
			"TFCK_META 4 A cloud block cannot refer to other objects",
			"TFCK_META 6 A cloud block cannot refer to other objects",
			"TFCK_META 7 workspaces accepts name or tags, not both",
			"TFCK_UNTYPED 1 var.a has no type, so tfck and Terraform accept any value",
		}},
		{"cloud tags only", "terraform {\n  cloud {\n    organization = \"a\"\n    workspaces {\n      tags = [\"a\"]\n    }\n  }\n}\n", nil},
		{"provider names", "provider \"Aws\" {}\nterraform {\n  required_providers {\n    Foo = { source = \"hashicorp/foo\" }\n  }\n  provider_meta \"Bar\" {}\n}\n", []string{
			"TFCK_META 4 Invalid provider local name",
			"TFCK_NAME 1 Invalid provider local name",
			"TFCK_NAME 6 Invalid provider local name",
		}},
		{"provider aliases and reserved arguments", "provider \"aws\" {\n  alias = \"not valid\"\n}\nprovider \"google\" {\n  alias = \"ok\"\n  version = \"not a version\"\n  count = 1\n  for_each = {}\n  depends_on = []\n  source = \"x\"\n  lifecycle {}\n  _ {}\n}\nprovider \"random\" {\n  alias = [1]\n}\n", []string{
			"TFCK_ARGUMENT 10 Reserved provider argument source",
			"TFCK_ARGUMENT 7 Reserved provider argument count",
			"TFCK_ARGUMENT 8 Reserved provider argument for_each",
			"TFCK_ARGUMENT 9 Reserved provider argument depends_on",
			"TFCK_BLOCK 11 Reserved provider lifecycle block",
			"TFCK_META 15 alias requires a constant string value",
			"TFCK_META 2 Invalid provider alias name",
			"TFCK_META 6 Invalid version constraint",
			"TFCK_PROVIDER 15 Invalid provider configuration alias [constant provider alias identifier]",
			"TFCK_PROVIDER 2 Invalid provider configuration alias [constant provider alias identifier]",
		}},
		{"provider_meta references", "variable \"a\" { default = 1 }\nterraform {\n  provider_meta \"aws\" {\n    x = var.a\n    y = 1\n  }\n}\n", []string{
			"TFCK_META 4 Provider metadata cannot use variable references",
			"TFCK_UNTYPED 1 var.a has no type, so tfck and Terraform accept any value",
		}},
		{"backend and cloud", "terraform {\n  backend \"local\" {}\n}\nterraform {\n  cloud {\n    organization = \"a\"\n    workspaces {\n      name = \"a\"\n    }\n  }\n}\n", []string{
			"TFCK_META 5 Terraform cannot configure both backend and cloud",
		}},
		{"duplicate settings", "terraform {\n  provider_meta \"aws\" {}\n  provider_meta \"google\" {}\n}\nterraform {\n  provider_meta \"aws\" {}\n}\n", []string{
			"TFCK_DUPLICATE 6 Duplicate provider_meta block",
		}},
		{"requirement keys", "terraform {\n  required_providers {\n    aws = {\n      \"source\" = \"hashicorp/aws\"\n      (1 + 1) = \"x\"\n      (null) = \"x\"\n      version = \"~> 5.0\"\n    }\n  }\n}\n", []string{
			"TFCK_META 5 Expected a static provider requirement name",
			"TFCK_META 6 Expected a static provider requirement name",
		}},
		{"requirement key expressions", "terraform {\n  required_providers {\n    aws = {\n      (var.k) = \"x\"\n    }\n    google = {\n      versio = \"1\"\n      source = \"hashicorp/google\"\n    }\n  }\n}\n", []string{
			"TFCK_ARGUMENT 7 Unsupported provider requirement versio -> version [configuration_aliases, version]",
			"TFCK_META 4 Expected a static provider requirement name",
		}},
		{"requirement values", "terraform {\n  required_providers {\n    a = { source = null }\n    b = { source = 1 }\n    c = { source = \"a/b/c/d\" }\n    d = { version = \"nope\" }\n    e = { version = null }\n    g = \"nope\"\n    h = \"1.0\"\n  }\n}\n", []string{
			"TFCK_META 3 source requires a constant string",
			"TFCK_META 4 source requires a constant string",
			"TFCK_META 5 Invalid provider source address",
			"TFCK_META 6 Invalid version constraint",
			"TFCK_META 7 version requires a constant string",
			"TFCK_META 8 Invalid version constraint",
		}},
		{"module meta suggestion skips used names", "module \"a\" {\n  source = \"./child\"\n  count = 1\n  coun = 1\n  enable = true\n  enabl = true\n}\n", []string{
			"TFCK_INPUT 4 Undeclared module input",
			"TFCK_INPUT 6 Undeclared module input",
		}},
		{"module reserved blocks", "module \"a\" {\n  source = \"./child\"\n  lifecycle {}\n  _ {\n    enable = true\n  }\n  _ {}\n}\n", []string{
			"TFCK_BLOCK 3 Reserved block type in module call",
			"TFCK_DUPLICATE 7 Duplicate module escaping block",
		}},
		{"module escaped duplicate", "module \"a\" {\n  source = \"./child\"\n  enable = true\n  _ {\n    enable = true\n  }\n}\n", []string{
			"TFCK_DUPLICATE 5 Duplicate module argument",
		}},
		{"module without source", "module \"a\" {\n  sourc = \"./child\"\n}\n", []string{
			"TFCK_ARGUMENT 2 Unexpected module argument without a source sourc -> source [source]",
			"TFCK_REQUIRED 1 Module requires source",
		}},
		{"module source values", "module \"a\" {\n  source = \"\"\n}\nmodule \"b\" {\n  source = 1\n}\nmodule \"c\" {\n  source = null\n}\nmodule \"d\" {\n  source = \"./child\"\n  version = \"1.0\"\n}\nmodule \"e\" {\n  source = \"../x\"\n  version = \"1.0\"\n}\nmodule \"f\" {\n  source = \"a/b/c\"\n  version = \"nope\"\n}\nmodule \"g\" {\n  source = \"a/b/c\"\n  version = null\n}\n", []string{
			"TFCK_META 12 Local modules cannot specify version",
			"TFCK_META 16 Local modules cannot specify version",
			"TFCK_META 2 Module source requires a nonempty string",
			"TFCK_META 20 Invalid version constraint",
			"TFCK_META 5 Module source requires a nonempty string",
			"TFCK_META 8 Module source requires a nonempty string",
			"TFCK_MODULE 15 The directory of this module does not exist",
		}},
		{"module providers map", "module \"a\" {\n  source = \"./child\"\n  providers = []\n}\nmodule \"b\" {\n  source = \"./child\"\n  providers = {\n    aws = aws.x\n    aws = aws.y\n    \"a b c\" = aws\n    google = [1]\n  }\n}\n", []string{
			"TFCK_DUPLICATE 9 Duplicate provider configuration mapping",
			"TFCK_META 10 Expected a provider configuration reference",
			"TFCK_META 11 Expected a provider configuration reference",
			"TFCK_META 3 providers requires a static map",
			"TFCK_PROVIDER 8 No provider configuration aws.x in this module",
			"TFCK_PROVIDER 9 No provider configuration aws.y in this module",
		}},
		{"module argument typos", "module \"a\" {\n  source = \"./child\"\n  coun = 1\n  enabl = true\n}\n", []string{
			"TFCK_ARGUMENT 3 Unsupported module argument coun -> count [count, depends_on, enable, for_each, providers, version]",
			"TFCK_ARGUMENT 4 Unsupported module argument enabl -> enable [count, depends_on, enable, for_each, providers, version]",
		}},
	})
}
