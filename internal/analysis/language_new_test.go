package analysis

import "testing"

// Outcomes of Terraform 1.17.3 for syntax that 1.15 does not have.
func TestNewerLanguage(t *testing.T) {
	const action = "resource \"terraform_data\" \"a\" {\n  lifecycle {\n    action_trigger {\n      events = [after_create]\n      actions = [action.x_y.z]\n      on_failure = "
	const store = "resource \"terraform_data\" \"a\" {\n  store {\n    "
	const secret = "variable \"s\" {\n  type = string\n  ephemeral = true\n}\n"
	requirement := func(source string) string {
		return "terraform {\n  required_providers {\n    x = { source = " + source + " }\n  }\n}\n"
	}
	for _, tc := range []struct{ name, source, code string }{
		{"on_failure", action + "taint\n    }\n  }\n}\naction \"x_y\" \"z\" {}", ""},
		{"on_failure with unknown instances", "variable \"names\" { type = set(string) }\nresource \"terraform_data\" \"b\" {\n  for_each = var.names\n  lifecycle {\n    action_trigger {\n      events = [before_create]\n      actions = [action.x_y.z]\n      on_failure = halt\n    }\n  }\n}\naction \"x_y\" \"z\" {}", ""},
		{"on_failure typo", action + "retry\n    }\n  }\n}\naction \"x_y\" \"z\" {}", "TFCK_META"},
		{"store", secret + store + "input = var.s\n    version = 1\n  }\n}\noutput \"o\" { value = terraform_data.a.store.output }", ""},
		{"store typo", store + "versoin = 1\n  }\n}", "TFCK-V001"},
		{"provider source from a local", "locals { src = \"hashicorp/random\" }\n" + requirement("local.src"), ""},
		{"nested locals", "variable \"v\" {\n  type = string\n  const = true\n}\nlocals {\n  a = \"hashicorp/${var.v}\"\n  b = local.a\n}\n" + requirement("local.b"), ""},
		{"invalid source in a local", "locals { src = \"not a source\" }\n" + requirement("local.src"), "TFCK_META"},
		{"source from a resource", "resource \"terraform_data\" \"x\" {}\nlocals { src = terraform_data.x.id }\n" + requirement("local.src"), "TFCK_META"},
		{"source from an input", "variable \"v\" { type = string }\nlocals { src = var.v }\n" + requirement("local.src"), "TFCK_META"},
	} {
		got := ""
		for _, d := range check(t, snapshot(t, tc.source+"\n")).Diagnostics {
			if d.Severity == "error" {
				got = d.Code
			}
		}
		if got != tc.code {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.code)
		}
	}
	opt := childSnapshot(t, "module \"m\" { source = \"./child\" }")
	opt.Files["child/main.tf"] = []byte("resource \"terraform_data\" \"a\" {}\nimport {\n  to = terraform_data.b\n  id = \"x\"\n}\n")
	r := check(t, opt)
	if len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "TFCK_IMPORT" || r.Diagnostics[0].Severity != "warning" {
		t.Errorf("import in a module: %+v", r.Diagnostics)
	}
}
