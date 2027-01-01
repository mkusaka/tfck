package analysis

import "testing"

func TestLanguageMoves(t *testing.T) {
	languageLayouts(t, []languageLayout{
		{"chain of instances", map[string]string{
			"main.tf": "resource \"terraform_data\" \"z\" { count = 3 }\nmoved {\n  from = terraform_data.a[0]\n  to = terraform_data.a[1]\n}\nmoved {\n  from = terraform_data.a[1]\n  to = terraform_data.z[2]\n}\n",
		}, nil},
		{"swap of instances", map[string]string{
			"main.tf": "moved {\n  from = terraform_data.a[0]\n  to = terraform_data.a[1]\n}\nmoved {\n  from = terraform_data.a[1]\n  to = terraform_data.a[0]\n}\n",
		}, []string{
			"TFCK_MOVED 6 Cyclic dependency in move statements [moves ending at a final destination]",
		}},
		{"text keys", map[string]string{
			"main.tf": "moved {\n  from = terraform_data.a[\"x\"]\n  to = terraform_data.a[\"y\"]\n}\nmoved {\n  from = terraform_data.a[\"y\"]\n  to = terraform_data.a[\"x\"]\n}\n",
		}, []string{
			"TFCK_MOVED 6 Cyclic dependency in move statements [moves ending at a final destination]",
		}},
		{"distinct keys", map[string]string{
			"main.tf": "resource \"terraform_data\" \"z\" { for_each = toset([\"p\",\"q\"]) }\nmoved {\n  from = terraform_data.a[\"x\"]\n  to = terraform_data.z[\"p\"]\n}\nmoved {\n  from = terraform_data.a[\"y\"]\n  to = terraform_data.z[\"q\"]\n}\nmoved {\n  from = terraform_data.b[0]\n  to = terraform_data.c[0]\n}\nmoved {\n  from = terraform_data.b[1]\n  to = terraform_data.c[1]\n}\n",
		}, nil},
		{"resource cycle", map[string]string{
			"main.tf": "moved {\n  from = terraform_data.a\n  to = terraform_data.b\n}\nmoved {\n  from = terraform_data.b\n  to = terraform_data.a\n}\n",
		}, []string{
			"TFCK_MOVED 6 Cyclic dependency in move statements [moves ending at a final destination]",
		}},
		{"module cycle", map[string]string{
			"main.tf": "moved {\n  from = module.a\n  to = module.b\n}\nmoved {\n  from = module.b\n  to = module.a\n}\n",
		}, []string{
			"TFCK_MOVED 6 Cyclic dependency in move statements [moves ending at a final destination]",
		}},
		{"instance into whole", map[string]string{
			"main.tf": "moved {\n  from = terraform_data.a\n  to = terraform_data.b\n}\nmoved {\n  from = terraform_data.b[0]\n  to = terraform_data.a[0]\n}\n",
		}, []string{
			"TFCK_MOVED 6 Cyclic dependency in move statements [moves ending at a final destination]",
		}},
		{"whole and instance source", map[string]string{
			"main.tf": "resource \"terraform_data\" \"c\" {}\nresource \"terraform_data\" \"d\" { count = 1 }\nmoved {\n  from = terraform_data.a\n  to = terraform_data.c\n}\nmoved {\n  from = terraform_data.a[0]\n  to = terraform_data.d[0]\n}\n",
		}, nil},
		{"module contains resource", map[string]string{
			"main.tf": "moved {\n  from = module.a\n  to = module.b\n}\nmoved {\n  from = terraform_data.x\n  to = module.a.terraform_data.y\n}\nmoved {\n  from = module.b.terraform_data.y\n  to = terraform_data.x\n}\n",
		}, []string{
			"TFCK_MOVED 10 Cyclic dependency in move statements [moves ending at a final destination]",
		}},
		{"nested module move with child move", map[string]string{
			"main.tf":   "module \"b\" { source = \"./c\" }\nmoved {\n  from = module.a\n  to = module.b\n}\n",
			"c/main.tf": "resource \"terraform_data\" \"k\" {}\nmoved {\n  from = terraform_data.old\n  to = terraform_data.k\n}\n",
		}, nil},
		{"child cycle", map[string]string{
			"main.tf":   "module \"m\" {\n  source = \"./c\"\n  count = 2\n}\n",
			"c/main.tf": "moved {\n  from = terraform_data.a\n  to = terraform_data.b\n}\nmoved {\n  from = terraform_data.b\n  to = terraform_data.a\n}\n",
		}, []string{
			"c/main.tf TFCK_MOVED 6 Cyclic dependency in move statements [moves ending at a final destination]",
		}},
		{"child source still declared", map[string]string{
			"main.tf":   "module \"m\" { source = \"./c\" }\n",
			"c/main.tf": "resource \"terraform_data\" \"k\" {}\nmoved {\n  from = terraform_data.k\n  to = terraform_data.j\n}\n",
		}, []string{
			"c/main.tf TFCK_MOVED 3 Moved object still exists -> Remove or rename the source declaration, or remove the moved block. [no object at the moved source]",
		}},
		{"instance still declared", map[string]string{
			"main.tf": "resource \"terraform_data\" \"a\" { count = 2 }\nresource \"terraform_data\" \"b\" {}\nmoved {\n  from = terraform_data.a[1]\n  to = terraform_data.b\n}\n",
		}, []string{
			"TFCK_MOVED 4 Moved object still exists -> Remove or rename the source declaration, or remove the moved block. [no object at the moved source]",
		}},
		{"instance beyond the count", map[string]string{
			"main.tf": "resource \"terraform_data\" \"a\" { count = 2 }\nresource \"terraform_data\" \"b\" {}\nmoved {\n  from = terraform_data.a[5]\n  to = terraform_data.b\n}\n",
		}, nil},
		{"instance of another key type", map[string]string{
			"main.tf": "resource \"terraform_data\" \"a\" { count = 2 }\nresource \"terraform_data\" \"b\" {}\nmoved {\n  from = terraform_data.a[\"x\"]\n  to = terraform_data.b\n}\n",
		}, nil},
		{"unindexed source of counted resource", map[string]string{
			"main.tf": "resource \"terraform_data\" \"a\" { count = 2 }\nmoved {\n  from = terraform_data.a\n  to = terraform_data.a[0]\n}\n",
		}, nil},
		{"module instance", map[string]string{
			"main.tf":   "module \"m\" {\n  source = \"./c\"\n  for_each = toset([\"p\"])\n}\nmodule \"n\" { source = \"./c\" }\nmoved {\n  from = module.m[\"p\"]\n  to = module.n\n}\n",
			"c/main.tf": "resource \"terraform_data\" \"k\" {}\n",
		}, []string{
			"TFCK_MOVED 7 Moved object still exists -> Remove or rename the source declaration, or remove the moved block. [no object at the moved source]",
		}},
		{"module instance gone", map[string]string{
			"main.tf":   "module \"m\" {\n  source = \"./c\"\n  for_each = toset([\"p\"])\n}\nmoved {\n  from = module.m[\"gone\"]\n  to = module.m[\"p\"]\n}\n",
			"c/main.tf": "resource \"terraform_data\" \"k\" {}\n",
		}, nil},
		{"resource in gone instance", map[string]string{
			"main.tf":   "module \"m\" {\n  source = \"./c\"\n  count = 1\n}\nmoved {\n  from = module.m[3].terraform_data.k\n  to = module.m[0].terraform_data.k\n}\n",
			"c/main.tf": "resource \"terraform_data\" \"k\" {}\n",
		}, nil},
		{"resource in live instance", map[string]string{
			"main.tf":   "module \"m\" {\n  source = \"./c\"\n  count = 1\n}\nresource \"terraform_data\" \"z\" {}\nmoved {\n  from = module.m[0].terraform_data.k\n  to = terraform_data.z\n}\n",
			"c/main.tf": "resource \"terraform_data\" \"k\" {}\n",
		}, []string{
			"TFCK_MOVED 7 Moved object still exists -> Remove or rename the source declaration, or remove the moved block. [no object at the moved source]",
		}},
		{"data source is not moved", map[string]string{
			"main.tf": "data \"terraform_remote_state\" \"s\" { backend = \"local\" }\nmoved {\n  from = data.terraform_remote_state.s\n  to = data.terraform_remote_state.t\n}\n",
		}, []string{
			"TFCK_MOVED 3 Moved object still exists -> Remove or rename the source declaration, or remove the moved block. [no object at the moved source]",
		}},
	})
}
