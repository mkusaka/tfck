package analysis

import (
	"strings"
	"testing"
)

// What an evaluation error says was expected and found, as
// "expected|actual|suggestion". Nothing is said about sensitive values, and a
// lookup in the result of a for expression over an unknown collection is valid.
func TestValuesEvaluationDetails(t *testing.T) {
	for name, tc := range map[string]struct{ src, want string }{
		"cond":          {"variable \"b\" { type = bool }\noutput \"v\" { value = var.b ? {a=1} : \"x\" }", "object({a=number})|string|"},
		"operand":       {"output \"v\" { value = 1 + \"a\" }", "number|string|"},
		"operandL":      {"output \"v\" { value = \"a\" + 1 }", "number|string|"},
		"not":           {"output \"v\" { value = !\"a\" }", "bool|string|"},
		"condType":      {"output \"v\" { value = \"a\" ? 1 : 2 }", "bool|string|"},
		"nullCond":      {"locals { n = null }\noutput \"v\" { value = local.n ? 1 : 2 }", "bool|null|"},
		"filter":        {"output \"v\" { value = [for x in [1] : x if \"a\"] }", "bool|string|"},
		"iter":          {"output \"v\" { value = [for x in 1 : x] }", "list, set, tuple, map or object|number|"},
		"idxScalar":     {"locals { n = 1 }\noutput \"v\" { value = local.n[0] }", "||"},
		"idxKeyT":       {"locals { l = [1] }\noutput \"v\" { value = local.l[\"a\"] }", "||"},
		"idxKeyM":       {"locals { m = { a = 1 } }\noutput \"v\" { value = local.m[[1]] }", "string|tuple([number])|"},
		"idxNull":       {"locals { m = { a = 1 } }\noutput \"v\" { value = local.m[null] }", "||"},
		"idxMissing":    {"locals { l = [1] }\noutput \"v\" { value = local.l[3] }", "index 0|3|"},
		"argAbs":        {"output \"v\" { value = abs(\"a\") }", "number|string|"},
		"argSecond":     {"output \"v\" { value = replace(\"a\", [], \"b\") }", "string|tuple([])|"},
		"argVariadic":   {"output \"v\" { value = max(1, \"a\") }", "number|string|"},
		"argJoin":       {"output \"v\" { value = join(\",\", [\"a\"], 1) }", "list(string)|number|"},
		"argCore":       {"output \"v\" { value = core::upper([]) }", "string|tuple([])|"},
		"lengthBad":     {"output \"v\" { value = length(1) }", "string, list, tuple, set, map or object|number|"},
		"tonum":         {"output \"v\" { value = tonumber([]) }", "value convertible to number|tuple([])|"},
		"tobool":        {"output \"v\" { value = tobool(\"x\") }", "value convertible to bool|string|"},
		"tolist":        {"output \"v\" { value = tolist(\"x\") }", "value convertible to list(any)|string|"},
		"tomap":         {"output \"v\" { value = tomap(1) }", "value convertible to map(any)|number|"},
		"expandErr":     {"output \"v\" { value = abs([\"a\"]...) }", "number|string|"},
		"other":         {"output \"v\" { value = element([], 0) }", "||"},
		"merge":         {"output \"v\" { value = merge(1) }", "||"},
		"attr":          {"locals { o = { name = 1 } }\noutput \"v\" { value = local.o.nam }", "name||name"},
		"attrRel":       {"output \"v\" { value = [{ name = 1 }][0].nam }", "name||name"},
		"attrStr":       {"locals { s = \"x\" }\noutput \"v\" { value = local.s.nam }", "|string|"},
		"attrNull":      {"locals { n = null }\noutput \"v\" { value = local.n.nam }", "||"},
		"attrSens":      {"output \"v\" {\n value = sensitive({ name = 1 }).nam\n sensitive = true\n}", "||"},
		"attrLoop":      {"output \"v\" { value = [for x in [{ name = 1 }] : x.nam] }", "name||name"},
		"attrLoopSens":  {"output \"v\" {\n value = [for x in sensitive([{ name = 1 }]) : x.nam]\n sensitive = true\n}", "||"},
		"argSens":       {"output \"v\" {\n value = abs(sensitive(\"hidden\"))\n sensitive = true\n}", "number||"},
		"attrNested":    {"output \"v\" {\n value = [for y in sensitive([[{ name = 1 }]]) : [for x in y : x.nam]]\n sensitive = true\n}", "||"},
		"lookupProj":    {"variable \"l\" { type = list(string) }\nlocals { o = { for v in var.l : v => v } }\noutput \"v\" { value = lookup(local.o, \"k\", []) }", "-"},
		"lookupMap":     {"variable \"m\" { type = map(string) }\noutput \"v\" { value = lookup(var.m, \"k\", []) }", "||"},
		"lookupMerge":   {"variable \"l\" { type = list(string) }\noutput \"v\" { value = lookup(merge({}, { for v in var.l : v => v }), \"k\", []) }", "-"},
		"lookupTry":     {"variable \"l\" { type = list(string) }\noutput \"v\" { value = core::lookup(try({ for v in var.l : v => v }, {}), \"k\", []) }", "-"},
		"lookupCond":    {"variable \"l\" { type = list(string) }\noutput \"v\" { value = lookup(true ? { for v in var.l : v => v } : {}, \"k\", []) }", "-"},
		"resAttr":       {"resource \"terraform_data\" \"r\" {}\noutput \"v\" { value = terraform_data.r.nope }", "id, input, output, store, triggers_replace||"},
		"condInst":      {"variable \"n\" { type = number }\nresource \"terraform_data\" \"r\" { count = var.n }\noutput \"v\" { value = length(terraform_data.r) > 0 ? terraform_data.r[0].output : \"none\" }", "||"},
		"condInstList":  {"variable \"n\" { type = number }\nresource \"terraform_data\" \"r\" {\n count = var.n\n input = \"x\"\n}\noutput \"v\" { value = var.n > 0 ? terraform_data.r[0] : \"none\" }", "||"},
		"condInstSplat": {"variable \"n\" { type = number }\nresource \"terraform_data\" \"r\" { count = var.n }\nlocals { x = var.n > 0 ? terraform_data.r[0] : \"none\" }\noutput \"v\" { value = var.n > 0 ? local.x : \"no\" }", "||"},
		"condReal":      {"variable \"b\" { type = bool }\nresource \"terraform_data\" \"r\" { count = 1 }\noutput \"v\" { value = var.b ? {a=1} : terraform_data.r[*].id }", "object({a=number})|tuple([string])|"},
		"idxScalarDyn":  {"locals { n = 1 }\noutput \"v\" { value = local.n[upper(\"a\")] }", "list, tuple, map or object|number|"},
		"idxKeyDyn":     {"locals { l = [1] }\noutput \"v\" { value = local.l[upper(\"a\")] }", "number|string|"},
		"idxNullDyn":    {"locals { m = { a = 1 } }\noutput \"v\" { value = local.m[true ? null : \"a\"] }", "string|null|"},
	} {
		got := []string{}
		for _, d := range check(t, snapshot(t, tc.src)).Diagnostics {
			got = append(got, d.Expected+"|"+d.Actual+"|"+d.Suggestion)
		}
		if len(got) == 0 {
			got = []string{"-"}
		}
		if strings.Join(got, ";") != tc.want {
			t.Errorf("%s = %q, want %q", name, strings.Join(got, ";"), tc.want)
		}
	}
}
