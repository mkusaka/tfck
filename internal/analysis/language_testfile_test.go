package analysis

import "testing"

func TestLanguageTestFiles(t *testing.T) {
	languageLayouts(t, []languageLayout{
		{"assertions", map[string]string{
			"main.tf":       "variable \"name\" {\n  type    = string\n  default = \"x\"\n}\nvariable \"req\" { type = string }\nresource \"terraform_data\" \"a\" { input = var.name }\ndata \"terraform_remote_state\" \"s\" { backend = \"local\" }\nmodule \"m\" { source = \"./child\" }\nlocals { l = 1 }\noutput \"name\" { value = terraform_data.a.input }\ncheck \"c\" {\n  assert {\n    condition     = var.name != \"\"\n    error_message = \"m\"\n  }\n}\n",
			"a.tftest.hcl":  "variables {\n  name = \"x\"\n  req = \"r\"\n}\nrun \"a\" {\n  command = plan\n  assert {\n    condition     = var.name == \"x\" && (output.name == \"y\")\n    error_message = \"m\"\n  }\n  assert {\n    condition     = sensitive(var.name) == \"z\"\n    error_message = \"m\"\n  }\n  assert {\n    condition     = var.name == \"x\"\n    error_message = \"m\"\n  }\n  assert {\n    condition     = terraform_data.a.id == \"x\"\n    error_message = \"m\"\n  }\n  assert {\n    condition     = null\n    error_message = \"m\"\n  }\n  assert {\n    condition     = output.missing == 1\n    error_message = \"m\"\n  }\n  assert {\n    condition     = true\n    error_message = \"m\"\n  }\n}\n",
			"child/main.tf": "output \"o\" { value = 1 }\n",
		}, []string{
			"a.tftest.hcl TFCK_META 24 Condition must refer to an object in the configuration",
			"a.tftest.hcl TFCK_META 32 Condition must refer to an object in the configuration",
			"a.tftest.hcl TFCK_REFERENCE 28 Undeclared reference output.missing",
			"a.tftest.hcl TFCK_TEST 12 This assertion fails for the variables of the run",
			"a.tftest.hcl TFCK_TEST 8 This assertion fails for the variables of the run",
		}},
		{"state of an earlier run", map[string]string{
			"main.tf":      "variable \"v\" {\n  type    = string\n  default = \"one\"\n}\nresource \"terraform_data\" \"a\" {\n  input = var.v\n  lifecycle { ignore_changes = [input] }\n}\n",
			"a.tftest.hcl": "run \"first\" {\n  command = plan\n  variables { v = \"two\" }\n  assert {\n    condition     = terraform_data.a.input == \"one\"\n    error_message = \"m\"\n  }\n}\nrun \"seed\" {}\nrun \"later\" {\n  command = plan\n  variables { v = \"two\" }\n  assert {\n    condition     = terraform_data.a.input == \"one\"\n    error_message = \"m\"\n  }\n}\n",
		}, []string{"a.tftest.hcl TFCK_TEST 5 This assertion fails for the variables of the run"}},
		{"file for another module", map[string]string{
			"main.tf":            "",
			"ex/main.tf":         "output \"a\" { value = \"x\" }\n",
			"tests/data.txt":     "x",
			"tests/a.tftest.hcl": "run \"a\" {\n  command = plan\n  module { source = \"./ex\" }\n  assert {\n    condition     = output.a == file(\"tests/data.txt\")\n    error_message = \"m\"\n  }\n}\n",
		}, nil},
		{"parallel runs", map[string]string{
			"main.tf":       "variable \"name\" {\n  type    = string\n  default = \"x\"\n}\nvariable \"req\" { type = string }\nresource \"terraform_data\" \"a\" { input = var.name }\ndata \"terraform_remote_state\" \"s\" { backend = \"local\" }\nmodule \"m\" { source = \"./child\" }\nlocals { l = 1 }\noutput \"name\" { value = terraform_data.a.input }\ncheck \"c\" {\n  assert {\n    condition     = var.name != \"\"\n    error_message = \"m\"\n  }\n}\n",
			"a.tftest.hcl":  "variables {\n  req = \"r\"\n}\ntest {\n  parallel = true\n}\nrun \"a\" {\n  command = plan\n  variables {\n    name = run.b.name\n  }\n}\nrun \"b\" {\n  state_key = \"b\"\n  variables {\n    name = run.nope.name\n  }\n}\n",
			"child/main.tf": "output \"o\" { value = 1 }\n",
		}, []string{
			"a.tftest.hcl TFCK_REFERENCE 16 No earlier run block has this name",
		}},
		{"run order", map[string]string{
			"main.tf":       "variable \"name\" {\n  type    = string\n  default = \"x\"\n}\nvariable \"req\" { type = string }\nresource \"terraform_data\" \"a\" { input = var.name }\ndata \"terraform_remote_state\" \"s\" { backend = \"local\" }\nmodule \"m\" { source = \"./child\" }\nlocals { l = 1 }\noutput \"name\" { value = terraform_data.a.input }\ncheck \"c\" {\n  assert {\n    condition     = var.name != \"\"\n    error_message = \"m\"\n  }\n}\n",
			"a.tftest.hcl":  "variables {\n  req = \"r\"\n}\nrun \"first\" {\n  command = plan\n  variables {\n    name = run.second.name\n  }\n}\nrun \"second\" {\n  command = plan\n  variables {\n    name = run.frist.name\n    req = run.first.nme\n  }\n}\nrun \"second\" {\n  command = plan\n}\n",
			"child/main.tf": "output \"o\" { value = 1 }\n",
		}, []string{
			"a.tftest.hcl TFCK_DUPLICATE 17 Duplicate run block",
			"a.tftest.hcl TFCK_REFERENCE 13 No earlier run block has this name -> first",
			"a.tftest.hcl TFCK_REFERENCE 14 Undeclared reference output.nme",
			"a.tftest.hcl TFCK_REFERENCE 7 No earlier run block has this name",
		}},
		{"expect failures", map[string]string{
			"main.tf":       "variable \"name\" {\n  type    = string\n  default = \"x\"\n}\nvariable \"req\" { type = string }\nresource \"terraform_data\" \"a\" { input = var.name }\ndata \"terraform_remote_state\" \"s\" { backend = \"local\" }\nmodule \"m\" { source = \"./child\" }\nlocals { l = 1 }\noutput \"name\" { value = terraform_data.a.input }\ncheck \"c\" {\n  assert {\n    condition     = var.name != \"\"\n    error_message = \"m\"\n  }\n}\n",
			"a.tftest.hcl":  "variables {\n  name = \"x\"\n  req = \"r\"\n}\nrun \"a\" {\n  command = plan\n  expect_failures = [var.name, check.c, terraform_data.a, data.terraform_remote_state.s, output.name]\n}\nrun \"b\" {\n  command = plan\n  expect_failures = [check.d, local.l, module.m, run.a, var.none, \"x\"]\n  assert {\n    condition     = var.name == \"no\"\n    error_message = \"m\"\n  }\n}\nrun \"c\" {\n  command = plan\n  expect_failures = 1\n}\n",
			"child/main.tf": "output \"o\" { value = 1 }\n",
		}, []string{
			"a.tftest.hcl TFCK_REFERENCE 11 Undeclared check block",
			"a.tftest.hcl TFCK_REFERENCE 11 Undeclared reference var.none -> name",
			"a.tftest.hcl TFCK_TEST 11 expect_failures requires an object with custom conditions [a variable, output, check, resource or data source]",
			"a.tftest.hcl TFCK_TEST 11 expect_failures requires an object with custom conditions [a variable, output, check, resource or data source]",
			"a.tftest.hcl TFCK_TEST 11 expect_failures requires an object with custom conditions [a variable, output, check, resource or data source]",
			"a.tftest.hcl TFCK_TEST 11 expect_failures requires an object with custom conditions [a variable, output, check, resource or data source]",
			"a.tftest.hcl TFCK_TEST 19 expect_failures requires a list of references",
		}},
		{"overrides", map[string]string{
			"main.tf":       "variable \"name\" {\n  type    = string\n  default = \"x\"\n}\nvariable \"req\" { type = string }\nresource \"terraform_data\" \"a\" { input = var.name }\ndata \"terraform_remote_state\" \"s\" { backend = \"local\" }\nmodule \"m\" { source = \"./child\" }\nlocals { l = 1 }\noutput \"name\" { value = terraform_data.a.input }\ncheck \"c\" {\n  assert {\n    condition     = var.name != \"\"\n    error_message = \"m\"\n  }\n}\n",
			"a.tftest.hcl":  "variables {\n  req = \"r\"\n}\nrun \"a\" {\n  command = plan\n  override_resource { target = terraform_data.a }\n  override_resource { target = terraform_data.b }\n  override_resource { target = module.m }\n  override_data { target = data.terraform_remote_state.s }\n  override_data { target = terraform_data.a }\n  override_module { target = module.m }\n  override_module { target = module.n }\n  override_module { target = terraform_data.a }\n  override_ephemeral { target = terraform_data.a }\n  override_data {}\n}\n",
			"child/main.tf": "output \"o\" { value = 1 }\n",
		}, []string{
			"a.tftest.hcl TFCK_REQUIRED 15 Override requires a target",
			"a.tftest.hcl TFCK_TEST 7 The override target is not declared in the module under test, so it has no effect",
			"a.tftest.hcl TFCK_TEST 8 The override target is not declared in the module under test, so it has no effect",
			"a.tftest.hcl TFCK_TEST 10 The override target is not declared in the module under test, so it has no effect",
			"a.tftest.hcl TFCK_TEST 12 The override target is not declared in the module under test, so it has no effect",
			"a.tftest.hcl TFCK_TEST 13 The override target is not declared in the module under test, so it has no effect",
		}},
		{"replaced outputs", map[string]string{
			"main.tf":       "variable \"name\" {\n  type    = string\n  default = \"x\"\n}\nvariable \"req\" { type = string }\nresource \"terraform_data\" \"a\" { input = var.name }\ndata \"terraform_remote_state\" \"s\" { backend = \"local\" }\nmodule \"m\" { source = \"./child\" }\nlocals { l = 1 }\noutput \"name\" { value = terraform_data.a.input }\ncheck \"c\" {\n  assert {\n    condition     = var.name != \"\"\n    error_message = \"m\"\n  }\n}\n",
			"a.tftest.hcl":  "variables {\n  name = \"x\"\n  req = \"r\"\n}\nrun \"a\" {\n  command = plan\n  override_module {\n    target = module.m\n  }\n  assert {\n    condition     = var.name == \"no\"\n    error_message = \"m\"\n  }\n}\nrun \"b\" {\n  command = plan\n  plan_options {\n    target = [terraform_data.a]\n  }\n  assert {\n    condition     = var.name == \"no\"\n    error_message = \"m\"\n  }\n}\nrun \"c\" {\n  command = plan\n  plan_options {\n    refresh = false\n  }\n  assert {\n    condition     = var.name == \"no\"\n    error_message = \"m\"\n  }\n}\n",
			"child/main.tf": "output \"o\" { value = 1 }\n",
		}, []string{
			"a.tftest.hcl TFCK_TEST 31 This assertion fails for the variables of the run",
		}},
		{"file override module", map[string]string{
			"main.tf":       "variable \"name\" {\n  type    = string\n  default = \"x\"\n}\nvariable \"req\" { type = string }\nresource \"terraform_data\" \"a\" { input = var.name }\ndata \"terraform_remote_state\" \"s\" { backend = \"local\" }\nmodule \"m\" { source = \"./child\" }\nlocals { l = 1 }\noutput \"name\" { value = terraform_data.a.input }\ncheck \"c\" {\n  assert {\n    condition     = var.name != \"\"\n    error_message = \"m\"\n  }\n}\n",
			"a.tftest.hcl":  "variables {\n  name = \"x\"\n  req = \"r\"\n}\noverride_module {\n  target = module.m\n}\nrun \"a\" {\n  command = plan\n  assert {\n    condition     = var.name == \"no\"\n    error_message = \"m\"\n  }\n}\n",
			"child/main.tf": "output \"o\" { value = 1 }\n",
		}, nil},
		{"command and duplicates", map[string]string{
			"main.tf":       "variable \"name\" {\n  type    = string\n  default = \"x\"\n}\nvariable \"req\" { type = string }\nresource \"terraform_data\" \"a\" { input = var.name }\ndata \"terraform_remote_state\" \"s\" { backend = \"local\" }\nmodule \"m\" { source = \"./child\" }\nlocals { l = 1 }\noutput \"name\" { value = terraform_data.a.input }\ncheck \"c\" {\n  assert {\n    condition     = var.name != \"\"\n    error_message = \"m\"\n  }\n}\n",
			"a.tftest.hcl":  "variables {\n  req = \"r\"\n}\nrun \"a\" {\n  command = plan\n}\nrun \"a\" {\n  command = plan\n}\nrun \"b\" {\n  command = destroy\n}\nrun \"c\" {\n  command = apply\n}\n",
			"child/main.tf": "output \"o\" { value = 1 }\n",
		}, []string{
			"a.tftest.hcl TFCK_DUPLICATE 7 Duplicate run block",
			"a.tftest.hcl TFCK_TEST 11 Invalid run command [plan or apply]",
		}},
		{"variables", map[string]string{
			"main.tf":       "variable \"name\" {\n  type    = string\n  default = \"x\"\n}\nvariable \"req\" { type = string }\nresource \"terraform_data\" \"a\" { input = var.name }\ndata \"terraform_remote_state\" \"s\" { backend = \"local\" }\nmodule \"m\" { source = \"./child\" }\nlocals { l = 1 }\noutput \"name\" { value = terraform_data.a.input }\ncheck \"c\" {\n  assert {\n    condition     = var.name != \"\"\n    error_message = \"m\"\n  }\n}\n",
			"a.tftest.hcl":  "variables {\n  req = var.nope\n}\nrun \"a\" {\n  command = plan\n  variables {\n    extra = \"e\"\n    name = var.extra\n  }\n  assert {\n    condition     = var.extra == \"e\"\n    error_message = \"m\"\n  }\n  assert {\n    condition     = var.name == \"x\"\n    error_message = \"m\"\n  }\n}\n",
			"child/main.tf": "output \"o\" { value = 1 }\n",
		}, []string{
			"a.tftest.hcl TFCK_REFERENCE 2 Undeclared reference var.nope -> name",
			"a.tftest.hcl TFCK_REFERENCE 8 Undeclared reference var.extra",
			"a.tftest.hcl TFCK_TEST 7 The module under test does not declare the variable extra",
		}},
		{"missing required", map[string]string{
			"main.tf":       "variable \"name\" {\n  type    = string\n  default = \"x\"\n}\nvariable \"req\" { type = string }\nresource \"terraform_data\" \"a\" { input = var.name }\ndata \"terraform_remote_state\" \"s\" { backend = \"local\" }\nmodule \"m\" { source = \"./child\" }\nlocals { l = 1 }\noutput \"name\" { value = terraform_data.a.input }\ncheck \"c\" {\n  assert {\n    condition     = var.name != \"\"\n    error_message = \"m\"\n  }\n}\n",
			"a.tftest.hcl":  "run \"a\" {\n  command = plan\n}\n",
			"child/main.tf": "output \"o\" { value = 1 }\n",
		}, []string{
			"a.tftest.hcl TFCK_TEST 1 The run does not supply the required variable req",
		}},
		{"module source", map[string]string{
			"main.tf":       "variable \"name\" {\n  type    = string\n  default = \"x\"\n}\nvariable \"req\" { type = string }\nresource \"terraform_data\" \"a\" { input = var.name }\ndata \"terraform_remote_state\" \"s\" { backend = \"local\" }\nmodule \"m\" { source = \"./child\" }\nlocals { l = 1 }\noutput \"name\" { value = terraform_data.a.input }\ncheck \"c\" {\n  assert {\n    condition     = var.name != \"\"\n    error_message = \"m\"\n  }\n}\n",
			"setup/main.tf": "variable \"n\" {}\noutput \"o\" { value = 1 }\n",
			"a.tftest.hcl":  "variables {\n  req = \"r\"\n}\nrun \"a\" {\n  command = plan\n  module {\n    source = \"./setup\"\n  }\n  variables {\n    n = 1\n  }\n}\nrun \"b\" {\n  command = plan\n  module {\n    source = \"./nowhere\"\n  }\n}\nrun \"c\" {\n  command = plan\n  module {\n    source = \"hashicorp/x/aws\"\n  }\n}\nrun \"d\" {\n  command = plan\n  module {\n    source = 1\n  }\n}\nrun \"e\" {\n  command = plan\n  module {}\n}\nrun \"f\" {\n  command = plan\n  variables {\n    name = run.a.o\n  }\n  assert {\n    condition     = run.a.o == 1\n    error_message = \"m\"\n  }\n  assert {\n    condition     = run.a.zz == 1\n    error_message = \"m\"\n  }\n}\n",
			"child/main.tf": "output \"o\" { value = 1 }\n",
		}, []string{
			"a.tftest.hcl TFCK_MODULE 16 Module directory does not exist",
			"a.tftest.hcl TFCK_REQUIRED 33 The argument \"source\" is required, but no definition was found.",
		}},
		{"root run outputs", map[string]string{
			"main.tf":       "variable \"name\" {\n  type    = string\n  default = \"x\"\n}\nvariable \"req\" { type = string }\nresource \"terraform_data\" \"a\" { input = var.name }\ndata \"terraform_remote_state\" \"s\" { backend = \"local\" }\nmodule \"m\" { source = \"./child\" }\nlocals { l = 1 }\noutput \"name\" { value = terraform_data.a.input }\ncheck \"c\" {\n  assert {\n    condition     = var.name != \"\"\n    error_message = \"m\"\n  }\n}\n",
			"a.tftest.hcl":  "variables {\n  req = \"r\"\n}\nrun \"a\" {\n  command = plan\n}\nrun \"b\" {\n  command = plan\n  variables {\n    name = run.a.nam\n    req = run.a.name\n  }\n}\nrun \"c\" {\n  command = plan\n  assert {\n    condition     = run.a.name == \"x\" && run.nope.x == 1\n    error_message = \"m\"\n  }\n}\n",
			"child/main.tf": "output \"o\" { value = 1 }\n",
		}, []string{
			"a.tftest.hcl TFCK_REFERENCE 10 Undeclared reference output.nam",
			"a.tftest.hcl TFCK_REFERENCE 17 No earlier run block has this name",
		}},
		{"layout", map[string]string{
			"main.tf":               "variable \"name\" {\n  type    = string\n  default = \"x\"\n}\nvariable \"req\" { type = string }\nresource \"terraform_data\" \"a\" { input = var.name }\ndata \"terraform_remote_state\" \"s\" { backend = \"local\" }\nmodule \"m\" { source = \"./child\" }\nlocals { l = 1 }\noutput \"name\" { value = terraform_data.a.input }\ncheck \"c\" {\n  assert {\n    condition     = var.name != \"\"\n    error_message = \"m\"\n  }\n}\n",
			".hidden.tftest.hcl":    "run \"a\" {\n  command = plan\n}\n",
			"a.tftest.json":         "{\"run\":{\"j\":{\"command\":\"bad\"}}}",
			"d1/d2/b.tftest.hcl":    "variables {\n  req = \"r\"\n}\nrun \"a\" {\n  command = plan\n  command_ = 1\n}\n",
			"d1/d2/d3/c.tftest.hcl": "run \"a\" {\n  command = plan\n  bad = 1\n}\n",
			".d/x.tftest.hcl":       "run \"a\" {\n  command = plan\n  bad = 1\n}\n",
			"child/x.tftest.hcl":    "run \"a\" {\n  command = plan\n  bad = 1\n}\n",
			"tests/main.tf":         "terraform {}\n",
			"tests/t.tftest.hcl":    "variables {\n  req = \"r\"\n}\nrun \"a\" {\n  command = plan\n  bad = 1\n}\n",
			"child/main.tf":         "output \"o\" { value = 1 }\n",
		}, []string{
			"a.tftest.json TFCK_TEST 1 Invalid run command [plan or apply]",
			"a.tftest.json TFCK_TEST 1 The run does not supply the required variable req",
			"d1/d2/b.tftest.hcl TFCK_ARGUMENT 6 Unsupported argument command_ [expect_failures, parallel, providers, skip_cleanup, state_key]",
			"tests/t.tftest.hcl TFCK_ARGUMENT 6 Unsupported argument bad [expect_failures, parallel, providers, skip_cleanup, state_key]",
		}},
	})
}
