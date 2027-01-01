package analysis

import "testing"

func TestLanguageStaticValues(t *testing.T) {
	languageTable(t, []languageCase{
		{"typed null requirement key and values", "terraform {\n  required_providers {\n    aws = {\n      (true ? null : \"x\") = \"x\"\n      source = (true ? null : \"x\")\n      version = (true ? null : \"x\")\n    }\n  }\n}\n", []string{
			"TFCK_META 4 Expected a static provider requirement name",
			"TFCK_META 5 source requires a constant string",
			"TFCK_META 6 version requires a constant string",
		}},
		{"null constants", "output \"a\" {\n  value       = 1\n  description = null\n}\nprovider \"x\" {\n  alias   = null\n  version = null\n}\nremoved {\n  from = terraform_data.a\n  lifecycle {\n    destroy = 1\n  }\n}\n", []string{
			"TFCK_META 12 destroy requires a constant bool value",
			"TFCK_META 3 description requires a constant string value",
			"TFCK_META 6 alias requires a constant string value",
			"TFCK_PROVIDER 6 Invalid provider configuration alias [constant provider alias identifier]",
		}},
		{"legacy requirement form is checked once", "terraform {\n  required_providers {\n    a = \"1.0\"\n    b = upper(\"x\")\n    c = 1 == 1\n  }\n}\n", []string{
			"TFCK_META 4 b requires a constant string value",
			"TFCK_META 5 Invalid version constraint",
		}},
		{"requirement suggestion skips keys already present", "terraform {\n  required_providers {\n    a = {\n      source  = \"hashicorp/a\"\n      version = \"1.0\"\n      sourc   = \"x\"\n    }\n  }\n}\n", []string{
			"TFCK_ARGUMENT 6 Unsupported provider requirement sourc [configuration_aliases]",
		}},
		{"JSON duplicate metadata property", "JSON{\"terraform\":{\"provider_meta\":{\"aws\":{\"x\":1,\"x\":2}}}}", []string{
			"main.tf.json TFCK_EXPRESSION 1 Invalid configuration",
		}},
		{"duplicate escaping block is ignored", "module \"a\" {\n  source = \"./child\"\n  lifecycle {}\n  _ {}\n  _ {\n    enable = true\n  }\n  enable = true\n}\n", []string{
			"TFCK_BLOCK 3 Reserved block type in module call",
			"TFCK_DUPLICATE 5 Duplicate module escaping block",
		}},
		{"module source and version that cannot be evaluated", "variable \"c\" {\n  type  = string\n  const = true\n}\nmodule \"a\" {\n  source = var.c\n}\nmodule \"b\" {\n  source  = \"a/b/c\"\n  version = var.c\n}\n", nil},
	})
}
