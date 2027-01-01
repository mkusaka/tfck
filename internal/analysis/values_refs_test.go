package analysis

import (
	"fmt"
	"strings"
	"testing"
)

// Findings as "code severity line". Rules that need no values also hold in
// branches and inside try, and yield to an error at the same place.
func TestValuesReferenceAndCallRules(t *testing.T) {
	for name, tc := range map[string]struct{ src, want string }{
		"noKey":         {"resource \"terraform_data\" \"r\" {}\noutput \"v\" { value = terraform_data.r[0].output }", "TFCK_EXPRESSION error 2"},
		"noKeyTry":      {"resource \"terraform_data\" \"r\" {}\noutput \"v\" { value = try(terraform_data.r[\"a\"].output, 1) }", "TFCK_REFERENCE error 2"},
		"needKeyCount":  {"resource \"terraform_data\" \"r\" { count = 2 }\noutput \"v\" { value = terraform_data.r.output }", "TFCK_EXPRESSION error 2"},
		"needKeyEach":   {"resource \"terraform_data\" \"r\" { for_each = toset([\"a\"]) }\noutput \"v\" { value = can(terraform_data.r.output) }", "TFCK_REFERENCE error 2"},
		"splat":         {"resource \"terraform_data\" \"r\" { count = 2 }\noutput \"v\" { value = terraform_data.r[*].output }", ""},
		"dynKey":        {"variable \"i\" { type = number }\nresource \"terraform_data\" \"r\" { count = 2 }\noutput \"v\" { value = terraform_data.r[var.i].output }", ""},
		"dynNoCount":    {"variable \"i\" { type = number }\nresource \"terraform_data\" \"r\" { }\noutput \"v\" { value = try(terraform_data.r[var.i], 1) }", ""},
		"keyOk":         {"resource \"terraform_data\" \"r\" { count = 2 }\noutput \"v\" { value = terraform_data.r[0].output }", ""},
		"badAttr":       {"resource \"terraform_data\" \"r\" {}\noutput \"v\" { value = try(terraform_data.r.nope, 1) }", "TFCK_EXPRESSION error 2"},
		"badAttrIdx":    {"resource \"terraform_data\" \"r\" { count = 2 }\noutput \"v\" { value = try(terraform_data.r[0].nope, 1) }", "TFCK_EXPRESSION error 2"},
		"badFn":         {"output \"v\" { value = false ? lenght([]) : 1 }", "TFCK_EXPRESSION warning 1"},
		"coreFn":        {"output \"v\" { value = core::abs(1) }", ""},
		"many":          {"output \"v\" { value = try(abs(1, 2), 1) }", "TFCK_EXPRESSION warning 1"},
		"variadic":      {"output \"v\" { value = max(1, 2, 3) }", ""},
		"expand":        {"output \"v\" { value = try(abs([1]...), 1) }", ""},
		"sameLine":      {"output \"v\" { value = abs(\"a\", 2) }", "TFCK_EXPRESSION error 1"},
		"otherLine":     {"output \"v\" {\n  value = [\n    try(abs(1, 2), 1),\n    abs(\"a\")]\n}", "TFCK_EXPRESSION warning 3; TFCK_EXPRESSION error 4"},
		"sameLineApart": {"output \"v\" {\n  value = [abs(\"a\"), try(abs(1, 2), 1)]\n}", "TFCK_EXPRESSION error 2; TFCK_EXPRESSION warning 2"},
		"bareTry":       {"output \"v\" { value = try(dev, 1) }", "TFCK_REFERENCE error 1"},
		"bareIdxTry":    {"output \"v\" { value = try(dev[0], 1) }", ""},
		"multi":         {"output \"v\" {\n  value = abs(1,\n  2)\n}", "TFCK_EXPRESSION error 3"},
	} {
		got := []string{}
		for _, d := range check(t, snapshot(t, tc.src)).Diagnostics {
			got = append(got, fmt.Sprintf("%s %s %d", d.Code, d.Severity, d.Range.Line))
		}
		if strings.Join(got, "; ") != tc.want {
			t.Errorf("%s = %q, want %q", name, strings.Join(got, "; "), tc.want)
		}
	}
}
