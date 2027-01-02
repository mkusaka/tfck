package analysis

import (
	"strings"
	"testing"
)

// Whether these instances exist is unknown, but not what each would be.
func TestInstancesIfCreated(t *testing.T) {
	const on = "variable \"on\" { type = bool }\n"
	const rules = "locals { rules = [{ port = 1, name = \"a\" }, { port = 2 }] }\n"
	item := func(body string) string { return on + rules + "resource \"terraform_data\" \"a\" {\n" + body + "\n}\n" }
	for _, tc := range []struct{ name, source, want string }{
		{"entry without a field", item("count = var.on ? length(local.rules) : 0\ninput = local.rules[count.index].name"), "Unsupported attribute"},
		{"every entry has it", item("count = var.on ? length(local.rules) : 0\ninput = local.rules[count.index].port"), ""},
		{"none first", item("count = var.on ? 0 : length(local.rules)\ninput = local.rules[count.index].name"), "Unsupported attribute"},
		{"index of the only one", item("count = var.on ? 1 : 0\ninput = [\"a\"][count.index + 1]"), "Invalid index"},
		{"through a local", item("count = local.n\ninput = local.rules[count.index].name") + "locals { n = var.on ? length(local.rules) : 0 }\n", "Unsupported attribute"},
		{"both arms create some", item("count = var.on ? 1 : 2\ninput = local.rules[count.index].name"), ""},
		{"unknown number", item("count = var.on ? length(var.names) : 0\ninput = local.rules[count.index].name") + "variable \"names\" { type = list(string) }\n", ""},
		{"for_each over entries", item("for_each = var.on ? { a = { port = 1 }, b = { name = \"b\" } } : {}\ninput = each.value.port"), "Missing map element"},
		{"for_each over names", item("for_each = var.on ? toset([\"a\", \"b\"]) : toset([])\ninput = { a = 1 }[each.key]"), "Invalid index"},
		{"for_each whose entries fit", item("for_each = var.on ? { a = { port = 1 } } : {}\ninput = each.value.port"), ""},
		{"only with an element elsewhere", item("for_each = var.names\ninput = terraform_data.b[0].id") + "variable \"names\" { type = set(string) }\nresource \"terraform_data\" \"b\" { count = 0 }\n", ""},
		{"wrong index whenever it exists", item("for_each = var.names\ninput = [1, 2][5]") + "variable \"names\" { type = set(string) }\n", "Invalid index"},
		{"another operand decides", item("count = var.on && false ? 1 : 0\ninput = local.rules[count.index + 5].port"), ""},
		{"through a local that is off", item("count = (local.off && var.on) ? 1 : 0\ninput = local.rules[count.index + 5].port") + "locals { off = false }\n", ""},
		{"type of the arm that is not taken", item("for_each = var.on && false ? toset([var.name]) : []\ninput = each.key") + "variable \"name\" { type = string }\n", ""},
		{"known condition and an unknown arm", item("for_each = local.yes && local.off ? toset(local.names) : []\ninput = each.key") + "variable \"names\" { type = list(string) }\nlocals {\n  yes = true\n  off = false\n  names = length(var.names) == 0 ? [\"a\"] : var.names\n}\n", ""},
		{"decided for the other arm", item("for_each = var.on || true ? { a = 1 } : {}\ninput = [1][5]"), "Invalid index"},
		{"more than are analyzed", item("count = var.on ? 100 : 0\ninput = local.rules[count.index].port"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			found := ""
			for _, d := range check(t, snapshot(t, tc.source)).Diagnostics {
				if d.Severity == "error" {
					found += d.Message + "\n"
				}
			}
			if tc.want == "" && found != "" || tc.want != "" && !strings.Contains(found, tc.want) {
				t.Errorf("got %q, want %q", found, tc.want)
			}
		})
	}
}
