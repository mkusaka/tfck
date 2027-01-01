package analysis

import "testing"

func TestLanguageSettingsRules(t *testing.T) {
	languageLayouts(t, []languageLayout{
		{"init settings", map[string]string{
			"main.tf": "terraform {\n  required_version = 1\n  experiments      = [x]\n  language         = TF2030\n  backend \"s4\" {\n    bucket = var.a\n  }\n}\nvariable \"a\" { default = \"x\" }\n",
		}, []string{
			"TFCK_META 2 required_version must be a string [string]",
			"TFCK_META 3 Released versions of Terraform do not accept experiments",
			"TFCK_META 4 Unsupported language edition [TF2021]",
			"TFCK_META 5 Unsupported backend type -> s3",
			"TFCK_META 6 A backend configuration cannot refer to this object",
			"TFCK_UNTYPED 9 var.a has no type, so tfck and Terraform accept any value",
		}},
		{"version text", map[string]string{
			"main.tf": "terraform {\n  required_version = \"bad\"\n  required_providers {}\n}\n",
		}, []string{
			"TFCK_META 2 Invalid version constraint",
		}},
		{"backend references", map[string]string{
			"main.tf": "terraform {\n  backend \"local\" {\n    path = \"${var.a}${var.b}${data.x.y}${module.m}${each.key}${count.index}${local.c}${path.module}\"\n  }\n}\nvariable \"a\" { default = \"x\" }\nvariable \"b\" {\n  default = \"x\"\n  const   = true\n}\nlocals { c = \"c\" }\n",
		}, []string{
			"TFCK_META 3 A backend configuration cannot refer to this object",
			"TFCK_META 3 A backend configuration cannot refer to this object",
			"TFCK_META 3 A backend configuration cannot refer to this object",
			"TFCK_META 3 A backend configuration cannot refer to this object",
			"TFCK_META 3 A backend configuration cannot refer to this object",
			"TFCK_UNTYPED 6 var.a has no type, so tfck and Terraform accept any value",
			"TFCK_UNTYPED 7 var.b has no type, so tfck and Terraform accept any value",
		}},
		{"builtins behind try", map[string]string{
			"main.tf": "locals {\n  a = try(each.key, \"x\")\n  b = can(count.index)\n  c = try(self.id, \"x\")\n  d = try(path.nope, \"x\")\n  e = try(terraform.nope, \"x\")\n  f = try(path.module, path.root, path.cwd)\n  g = try(terraform.workspace, \"x\")\n  h = try(terraform, \"x\")\n}\n",
		}, []string{
			"TFCK_REFERENCE 2 each is not available here. try and can cannot catch this",
			"TFCK_REFERENCE 3 count is not available here. try and can cannot catch this",
			"TFCK_REFERENCE 4 self is not available here. try and can cannot catch this",
			"TFCK_REFERENCE 5 Unsupported attribute of path. try and can cannot catch this",
			"TFCK_REFERENCE 6 Unsupported attribute of terraform. try and can cannot catch this",
			"TFCK_REFERENCE 9 Unsupported attribute of terraform. try and can cannot catch this",
		}},
		{"duplicate providers", map[string]string{
			"main.tf": "provider \"terraform\" {}\nprovider \"terraform\" {}\nprovider \"terraform\" { alias = \"a\" }\nprovider \"terraform\" { alias = \"a\" }\nprovider \"terraform\" { alias = \"b\" }\nprovider \"x\" { alias = \"a b\" }\nprovider \"x\" { alias = \"a b\" }\n",
		}, []string{
			"TFCK_DUPLICATE 2 Duplicate provider configuration",
			"TFCK_DUPLICATE 4 Duplicate provider configuration",
			"TFCK_META 6 Invalid provider alias name",
			"TFCK_META 7 Invalid provider alias name",
			"TFCK_PROVIDER 6 Invalid provider configuration alias [constant provider alias identifier]",
			"TFCK_PROVIDER 7 Invalid provider configuration alias [constant provider alias identifier]",
		}},
		{"module sources", map[string]string{
			"main.tf": "variable \"v\" { default = \"./child\" }\nvariable \"c\" {\n  default = \"./child\"\n  const   = true\n}\nmodule \"a\" { source = var.v }\nmodule \"b\" { source = var.c }\nmodule \"bare\" { source = \"modules/x\" }\nmodule \"words\" { source = \"not a source\" }\nmodule \"word\" { source = \"modules\" }\nmodule \"abs\" { source = \"/modules/x\" }\nmodule \"gh\" { source = \"github.com/a/b\" }\nmodule \"gl\" { source = \"gitlab.com/a/b\" }\nmodule \"bb\" { source = \"bitbucket.org/a/b\" }\nmodule \"s3\" { source = \"s3.amazonaws.com/a/b\" }\nmodule \"gcs\" { source = \"www.googleapis.com/storage/v1/a/b\" }\nmodule \"cn\" { source = \"s3.amazonaws.com.cn/a/b\" }\nmodule \"ver\" {\n  source  = \"git::https://example.com/x.git\"\n  version = \"1.0\"\n}\n",
		}, []string{
			"TFCK_META 10 Invalid module source address [./path, NAMESPACE/NAME/PROVIDER or a URL]",
			"TFCK_META 20 Only a module from a registry can specify version",
			"TFCK_META 6 A module source or version can only refer to variables with const = true",
			"TFCK_META 8 Invalid module source address -> ./modules/x [./path, NAMESPACE/NAME/PROVIDER or a URL]",
			"TFCK_META 9 Invalid module source address [./path, NAMESPACE/NAME/PROVIDER or a URL]",
			"TFCK_UNTYPED 1 var.v has no type, so tfck and Terraform accept any value",
			"TFCK_UNTYPED 2 var.c has no type, so tfck and Terraform accept any value",
		}},
		{"installed modules", map[string]string{
			"main.tf":                              "module \"reg\" {\n  source  = \"a/b/c\"\n  version = \"~> 1.0\"\n}\nmodule \"gh\" { source = \"github.com/o/r//sub?ref=v1\" }\nmodule \"old\" {\n  source  = \"a/b/d\"\n  version = \"~> 2.0\"\n}\nmodule \"moved\" { source = \"a/b/e\" }\nmodule \"escape\" { source = \"a/b/f\" }\nmodule \"own\" { source = \"a/b/g\" }\nmodule \"badver\" {\n  source  = \"a/b/c\"\n  version = \"nope\"\n}\n",
			".terraform/modules/modules.json":      "{\"Modules\":[{\"Key\":\"reg\",\"Dir\":\".terraform/modules/reg\",\"Source\":\"registry.terraform.io/a/b/c\",\"Version\":\"1.2.0\"},{\"Key\":\"gh\",\"Dir\":\".terraform/modules/gh/sub\",\"Source\":\"git::https://github.com/o/r.git//sub?ref=v1\",\"Version\":\"\"},{\"Key\":\"old\",\"Dir\":\".terraform/modules/reg\",\"Source\":\"registry.terraform.io/a/b/d\",\"Version\":\"1.0.0\"},{\"Key\":\"moved\",\"Dir\":\".terraform/modules/reg\",\"Source\":\"registry.terraform.io/a/b/other\"},{\"Key\":\"escape\",\"Dir\":\"../outside\",\"Source\":\"registry.terraform.io/a/b/f\"},{\"Key\":\"badver\",\"Dir\":\".terraform/modules/reg\",\"Source\":\"registry.terraform.io/a/b/c\",\"Version\":\"1.2.0\"}]}",
			".terraform/modules/reg/main.tf":       "locals { x = missing.a.b }\nvariable \"u\" {}\nlocals { y = var.nope }\n",
			".terraform/modules/gh/sub/main.tf":    "variable \"need\" { type = string }\n",
			".terraform/tfck/modules/modules.json": "{\"Modules\":[{\"Key\":\"own\",\"Dir\":\".terraform/tfck/modules/own\",\"Source\":\"registry.terraform.io/a/b/g\"}]}",
			".terraform/tfck/modules/own/main.tf":  "variable \"mine\" { type = string }\n",
		}, []string{
			".terraform/modules/gh/sub/main.tf TFCK_REQUIRED 1 Missing required input",
			".terraform/modules/reg/main.tf TFCK_REFERENCE 1 Undeclared reference missing.a. try and can cannot catch an undeclared name.",
			".terraform/modules/reg/main.tf TFCK_REFERENCE 3 Undeclared reference var.nope. try and can cannot catch an undeclared name.",
			".terraform/modules/reg/main.tf TFCK_REQUIRED 2 Missing required input",
			".terraform/tfck/modules/own/main.tf TFCK_REQUIRED 1 Missing required input",
			"TFCK_META 15 Invalid version constraint",
		}},
	})
}
