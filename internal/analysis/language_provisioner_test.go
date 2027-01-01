package analysis

import "testing"

func TestLanguageProvisioners(t *testing.T) {
	languageLayouts(t, []languageLayout{
		{"arguments and connections", map[string]string{
			"main.tf": "variable \"s\" { type = string }\nvariable \"l\" { type = list(string) }\nresource \"terraform_data\" \"a\" {\n  connection {\n    host = \"h\"\n    port = \"x\"\n  }\n  provisioner \"local-exec\" {\n    command     = var.s\n    interpreter = \"sh\"\n    quiet       = \"yes\"\n    nope        = 1\n  }\n  provisioner \"remote-exec\" {}\n  provisioner \"remote-exec\" {\n    inline = var.l\n    script = \"s\"\n  }\n  provisioner \"remote-exec\" {\n    inline  = null\n    scripts = var.l\n  }\n  provisioner \"file\" {\n    destination = \"d\"\n    content     = var.s\n  }\n  provisioner \"file\" {\n    destination = \"d\"\n    content     = \"c\"\n    source      = \"s\"\n  }\n  provisioner \"file\" {\n    content = \"c\"\n  }\n  provisioner \"chef\" {}\n  provisioner \"other\" {\n    anything = self.input\n  }\n}\nresource \"terraform_data\" \"b\" {\n  provisioner \"local-exec\" {\n    command = \"x\"\n    connection {\n      user = \"u\"\n    }\n  }\n}\nresource \"terraform_data\" \"c\" {\n  connection {\n    user = \"u\"\n  }\n  provisioner \"local-exec\" {\n    command = \"x\"\n    connection {\n      host = \"h\"\n    }\n  }\n}\nresource \"terraform_data\" \"d\" {\n  count = 0\n  provisioner \"local-exec\" {\n    interpreter = \"sh\"\n    nope        = 1\n  }\n  provisioner \"remote-exec\" {}\n}\nresource \"terraform_data\" \"e\" {\n  input = 1\n  connection {\n    host = terraform_data.a.id\n  }\n  provisioner \"local-exec\" {\n    when    = destroy\n    command = \"${var.s}${self.id}${path.module}${each.key}\"\n  }\n}\nresource \"terraform_data\" \"f\" {\n  for_each = toset([\"k\"])\n  provisioner \"local-exec\" {\n    when    = \"destroy\"\n    command = \"${each.key}${each.value}${count.index}${terraform.workspace}${local.x}\"\n  }\n}\nlocals { x = \"x\" }\n",
		}, []string{
			"TFCK_CONNECTION 43 Missing required argument host [host (string)]",
			"TFCK_CONNECTION 49 Missing required argument host [host (string)]",
			"TFCK_CONNECTION 6 Incorrect argument type for port [number]",
			"TFCK_EXPRESSION 74 Unsupported attribute key",
			"TFCK_EXPRESSION 81 Unsupported attribute index",
			"TFCK_PROVISIONER 10 Incorrect argument type for interpreter [list(string)]",
			"TFCK_PROVISIONER 11 Incorrect argument type for quiet [bool]",
			"TFCK_PROVISIONER 12 Unsupported argument [command, environment, interpreter, quiet, working_dir]",
			"TFCK_PROVISIONER 14 Invalid provisioner argument combination [exactly one of inline, script, scripts]",
			"TFCK_PROVISIONER 27 Invalid provisioner argument combination [exactly one of source, content]",
			"TFCK_PROVISIONER 32 Missing required argument destination [destination (string)]",
			"TFCK_PROVISIONER 35 This provisioner was removed from Terraform",
			"TFCK_PROVISIONER 61 Missing required argument command [command (string)]",
			"TFCK_PROVISIONER 62 Incorrect argument type for interpreter [list(string)]",
			"TFCK_PROVISIONER 63 Unsupported argument [command, environment, interpreter, quiet, working_dir]",
			"TFCK_PROVISIONER 65 Invalid provisioner argument combination [exactly one of inline, script, scripts]",
			"TFCK_PROVISIONER 70 A destroy-time provisioner cannot refer to other objects [self, count.index or each.key]",
			"TFCK_PROVISIONER 74 A destroy-time provisioner cannot refer to other objects [self, count.index or each.key]",
			"TFCK_PROVISIONER 81 A destroy-time provisioner cannot refer to other objects [self, count.index or each.key]",
			"TFCK_PROVISIONER 81 A destroy-time provisioner cannot refer to other objects [self, count.index or each.key]",
		}},
	})
}
