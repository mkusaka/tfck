package source

import (
	"math"
	"reflect"
	"testing"

	"github.com/mkusaka/tfck/internal/testutil"
)

func TestWrittenOutValidators(t *testing.T) {
	pattern := func(p string) Limit { return Limit{Kind: "regex", Pattern: p} }
	not := func(p string) Limit { return Limit{Kind: "not_regex", Pattern: p} }
	length := func(lower, upper int64) Limit { return Limit{Kind: "length_range", Min: lower, Max: upper} }
	const fail = "errors = append(errors, fmt.Errorf(\"no\"))"
	for _, tc := range []struct {
		name, body string
		want       []Limit
	}{
		{"pattern", `value := v.(string); if !regexp.MustCompile("^a").MatchString(value) { ` + fail + ` }`, []Limit{pattern("^a")}},
		{"result first", `value := v.(string); if matched := regexp.MustCompile("^a").Match([]byte(value)); !matched { ` + fail + ` }`, []Limit{pattern("^a")}},
		{"variables", `value, ok := v.(string); p := regexp.MustCompile("^a"); if !p.MatchString(value) || !name.MatchString(value) { ` + fail + ` }`, []Limit{pattern("^a"), pattern("^n")}},
		{"lengths", `value := v.(string); if len(value) < 2 { ` + fail + ` } else if len(value) > 5 { ` + fail + ` }`, []Limit{length(2, math.MaxInt64), length(0, 5)}},
		{"without a variable", `if len(v.(string)) == 0 { ` + fail + ` }`, []Limit{length(1, math.MaxInt64)}},
		{"returned error", `value := v.(string); if value == "" { return nil, []error{fmt.Errorf("no")} }`, []Limit{length(1, math.MaxInt64)}},
		{"empty passes", `value := v.(string); if value == "" { return }; if !name.MatchString(value) { ` + fail + ` }; if len(value) < 3 { ` + fail + ` }; if len(value) > 5 { ` + fail + ` }`, []Limit{pattern("^$|(?:^n)"), length(0, 5)}},
		// What follows applies to some values only.
		{"another way out", `value := v.(string); if strings.HasPrefix(value, "x") { return }; if !name.MatchString(value) { ` + fail + ` }`, nil},
		{"another branch for other values", `value := v.(string); if len(value) == 1 { if !name.MatchString(value) { ` + fail + ` } } else { if !regexp.MustCompile("^a.").MatchString(value) { ` + fail + ` } }`, nil},
		{"another text", `value := v.(string); value = strings.ToLower(value); if !name.MatchString(value) { ` + fail + ` }`, nil},
		{"only a warning", `value := v.(string); if !name.MatchString(value) { ws = append(ws, "old") }`, nil},
		{"only sometimes", `value := v.(string); if !name.MatchString(value) { if strict { ` + fail + ` } }`, nil},
		{"and", `value := v.(string); if strict && !name.MatchString(value) { ` + fail + ` }`, nil},
		{"match is wrong", `value := v.(string); if name.MatchString(value) { ` + fail + ` }`, []Limit{not("^n")}},
		{"match is wrong, and empty passes", `value := v.(string); if value == "" { return }; if name.MatchString(value) || regexp.MustCompile("x*").MatchString(value) { ` + fail + ` }`, []Limit{not("^n")}},
		{"match is wrong sometimes", `value := v.(string); if strict && name.MatchString(value) { ` + fail + ` }`, nil},
		{"unknown pattern", `value := v.(string); if !build(k).MatchString(value) { ` + fail + ` }`, nil},
		{"parser", `value := v.(string); if value == "" { return }; _, err := arn.Parse(value); if err != nil { ` + fail + `; return }`, []Limit{{Kind: "format", Pattern: "ARN", Optional: true}}},
		{"parser in a condition", `if _, _, err := net.ParseCIDR(v.(string)); err != nil { ` + fail + ` }`, []Limit{{Kind: "format", Pattern: "CIDR block"}}},
		{"parts of an ARN", `value := v.(string); parsed, err := arn.Parse(value); if err != nil { ` + fail + `; return }; if parsed.Partition == "" { ` + fail + ` } else if !regexp.MustCompile("^aws(-[a-z]+)*$").MatchString(parsed.Partition) { ` + fail + ` }; if parsed.Region != "" && !isRegion(parsed.Region) { ` + fail + ` }; ids := regexp.MustCompile("^([a-z]+|[0-9]{12})$"); if parsed.AccountID != "" && !ids.MatchString(parsed.AccountID) { ` + fail + ` }; if parsed.Resource == "" { ` + fail + ` }`, []Limit{{Kind: "format", Pattern: "ARN", Values: []string{"^arn:(?:aws(-[a-z]+)*):[^:]*:(?:[a-z]+-[0-9])?:(?:([a-z]+|[0-9]{12}))?:(?s:.+)"}}}},
		{"part of an ARN in a condition that is not read", `value := v.(string); parsed, err := arn.Parse(value); if err != nil { ` + fail + `; return }; if strict && !name.MatchString(parsed.Resource) { ` + fail + ` }`, []Limit{{Kind: "format", Pattern: "ARN"}}},
		{"another error", `value := v.(string); _, err := net.ParseCIDR(value); err = other(); if err != nil { ` + fail + ` }`, nil},
		{"parser must fail", `value := v.(string); _, _, err := net.ParseCIDR(value); if err == nil { ` + fail + ` }`, nil},
		{"match with an error", `value := v.(string); if bad, err := regexp.MatchString("^x", value); err != nil { return nil, []error{err} } else if bad { return nil, []error{fmt.Errorf("no")} }; if matched, err := regexp.MatchString("^a", value); err != nil { return nil, []error{err} } else if !matched { return nil, []error{fmt.Errorf("no")} }`, []Limit{not("^x"), pattern("^a")}},
		{"compiled by the provider", `value := v.(string); if !compile("^a").MatchString(value) { ` + fail + ` }`, []Limit{pattern("^a")}},
		{"joined constants", `value := v.(string); if !regexp.MustCompile("^" + joined + "$").MatchString(value) { ` + fail + ` }`, []Limit{pattern("^^nx$")}},
		{"trimmed", `value := v.(string); value = strings.TrimSpace(value); if len(value) < 1 { ` + fail + `; return }; if len(value) > 9 { ` + fail + ` }; if first := value[:1]; first != "{" { switch first { case "[": ` + fail + `; default: ` + fail + ` }; return }; if _, err := structure.NormalizeJsonString(v); err != nil { ` + fail + ` }`, []Limit{length(1, math.MaxInt64), {Kind: "format", Pattern: "JSON"}}},
		{"switch without a default", `value := v.(string); if k != "x" { switch value { case "[": ` + fail + ` }; return }; if !name.MatchString(value) { ` + fail + ` }`, nil},
		{"predicate", `value := v.(string); if !isName(value) { ` + fail + ` }`, []Limit{pattern("^n")}},
		{"passed on", `return validation.StringLenBetween(1, 3)(v, k)`, []Limit{length(1, 3)}},
		{"passed on by name", `return validation.IsUUID(v, k)`, []Limit{pattern("^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$")}},
		{"passed on through helpers", `return allOf(matches(name, "no"), validation.StringDoesNotMatch(regexp.MustCompile("-$"), "no"), validation.StringLenBetween(1, 3))(v, k)`, []Limit{pattern("^n"), not("-$"), length(1, 3)}},
		{"helper that takes only some", `return someOf(validation.StringLenBetween(1, 3))(v, k)`, nil},
		{"text in a variable", `value := v.(string); if !regexp.MustCompile(varText).MatchString(value) { ` + fail + ` }`, []Limit{pattern("^v")}},
		{"pattern in a local variable", `value := v.(string); p := "^a"; if !regexp.MustCompile(p).MatchString(value) { ` + fail + ` }`, []Limit{pattern("^a")}},
		{"local variable that changes", `value := v.(string); p := "^a"; p = other(p); if !regexp.MustCompile(p).MatchString(value) { ` + fail + ` }`, nil},
		{"formatted pattern", `value := v.(string); re := fmt.Sprintf("^"+nameTemplate+"%%{%d}$", "*", 3); if !regexp.MustCompile(re).MatchString(value) { ` + fail + ` }`, []Limit{pattern("^n[a-z]*%{3}$")}},
		{"formatted with something unknown", `value := v.(string); re := fmt.Sprintf("^%s$", other()); if !regexp.MustCompile(re).MatchString(value) { ` + fail + ` }`, nil},
		{"text at the end", `value := v.(string); if !strings.HasSuffix(value, ".") || strings.HasPrefix(value, "-") || strings.Contains(value, "__") { ` + fail + ` }`, []Limit{pattern("\\.$"), not("^-"), not("__")}},
		{"both branches fail", `value := v.(string); if _, _, err := net.ParseCIDR(value); err != nil { if strict { ` + fail + ` } else { ` + fail + ` }; return }; if len(value) > 9 { ` + fail + ` }`, []Limit{{Kind: "format", Pattern: "CIDR block"}, length(0, 9)}},
		{"errors that can be none", `value := v.(string); if _, more := other(v, k); len(more) == 0 { errors = append(errors, more...); return }; if !name.MatchString(value) { ` + fail + ` }`, nil},
		{"function that returns an error", `if err := isNetwork(v.(string)); err != nil { errors = append(errors, err); return }`, []Limit{{Kind: "format", Pattern: "CIDR network"}}},
		{"network", `value := v.(string); _, network, err := net.ParseCIDR(value); if err != nil { ` + fail + `; return }; if network == nil || value != network.String() { ` + fail + ` }`, []Limit{{Kind: "format", Pattern: "CIDR network"}}},
		{"constant number", `return validation.StringLenBetween(shortest, shortest*2)(v, k)`, []Limit{length(4, 8)}},
		{"network of the SDK", `return validation.IsCIDRNetwork(16, 28)(v, k)`, []Limit{{Kind: "format", Pattern: "CIDR network", Min: 16, Max: 28}}},
		{"helper with a local variable", `return named("x")(v, k)`, []Limit{pattern("^nx$"), length(1, 3)}},
		{"validator in a variable", `check := validation.StringMatch(name, ""); return check(v, k)`, []Limit{pattern("^n")}},
		{"alternatives", `return validation.Any(validation.StringIsEmpty, validation.StringMatch(name, ""), validation.StringInSlice([]string{"a.b"}, false))(v, k)`, []Limit{pattern("(?:^$)|(?:^n)|^a\\.b$")}},
		{"alternative values", `return validation.Any(validation.StringInSlice([]string{"a"}, false), validation.StringInSlice([]string{"b"}, false))(v, k)`, []Limit{{Kind: "enum", Values: []string{"a", "b"}}}},
		{"alternative that is not read", `return validation.Any(validation.StringMatch(name, ""), other(v))(v, k)`, nil},
		{"after errors of another", `ws, errors = other(v, k); if len(errors) > 0 { return }; value, _ := v.(string); if !strings.Contains(value, ".") { ` + fail + ` }`, []Limit{pattern("\\.")}},
		{"with other arguments", `return validation.StringLenBetween(1, 3)(k, k)`, nil},
	} {
		for _, form := range []string{"check", "made()"} {
			signature := "(v interface{}, k string) (ws []string, errors []error) { " + tc.body + "; return }\n"
			got, _, err := Read(t.Context(), testutil.SourceArchive(t, map[string]string{
				"go.mod": "module example.com/provider\n",
				"s/thing.go": "package s\nimport (\"fmt\"; \"net\"; \"strings\"; \"github.com/hashicorp/terraform-plugin-sdk/v2/helper/structure\"; \"github.com/aws/aws-sdk-go-v2/aws/arn\"; \"regexp\"; \"" + validationPackage + "\")\nvar _ = \"x_thing\"\nvar name = regexp.MustCompile(\"^n\")\nconst nameText = \"^n\"\nconst joined = nameText + \"x\"\nvar varText = \"^v\"\nfunc allOf(list ...schema.SchemaValidateFunc) schema.SchemaValidateFunc { return validation.All(list...) }\nfunc someOf(list ...schema.SchemaValidateFunc) schema.SchemaValidateFunc { return validation.All(list[1:]...) }\nfunc matches(r *regexp.Regexp, message string) schema.SchemaValidateFunc { return validation.StringMatch(r, message) }\nfunc compile(text string) *regexp.Regexp { return cache[text] }\nconst shortest = 4\nconst nameTemplate = \"n[a-z]%v\"\nfunc isNetwork(text string) error { _, network, err := net.ParseCIDR(text); if err != nil { return fmt.Errorf(\"no\") }; if !equal(text, network.String()) { return fmt.Errorf(\"no\") }; return nil }\nfunc named(end string) schema.SchemaValidateFunc { p := fmt.Sprintf(\"^n%s$\", end); return validation.All(validation.StringMatch(regexp.MustCompile(p), \"\"), validation.StringLenBetween(1, 3)) }\nfunc isRegion(s string) bool { return regexp.MustCompile(\"^[a-z]+-[0-9]$\").MatchString(s) }\nfunc isName(s string) bool { return regexp.MustCompile(nameText).MatchString(s) }\nfunc check" + signature +
					"func made() schema.SchemaValidateFunc { return func" + signature + "}\nvar _ = map[string]*schema.Schema{\"name\": {Type: schema.TypeString, Optional: true, ValidateFunc: " + form + "}}\n",
			}), map[string][]string{"x_thing": {"name"}}, nil)
			if err != nil || !reflect.DeepEqual(got["x_thing"].Limits["name"], tc.want) {
				t.Errorf("%s, %s: got %+v, want %+v (%v)", tc.name, form, got["x_thing"].Limits["name"], tc.want, err)
			}
		}
	}
}

func TestListsFromFunctions(t *testing.T) {
	got := readFields(t, map[string]string{
		"a": "{Type: schema.TypeString, Optional: true, ValidateFunc: validation.StringInSlice(verify.Listed(), false)}",
		"b": "{Type: schema.TypeString, Optional: true, ValidateFunc: verify.InSlice(verify.Listed(), true)}",
		"c": "{Type: schema.TypeString, Optional: true, ValidateFunc: validation.StringInSlice(verify.Number(), false)}",
		"d": "{Type: schema.TypeString, Optional: true, ValidateFunc: validation.StringInSlice(verify.AppendUnique(verify.Listed(), \"z\"), false)}",
		"e": "{Type: schema.TypeString, Optional: true, ValidateFunc: validation.StringInSlice(append(verify.Listed(), word), false)}",
		"f": "{Type: schema.TypeString, Optional: true, ValidateFunc: validation.StringInSlice(verify.Slice(names.Mode.Values(\"\")...), true)}",
		"g": "{Type: schema.TypeString, Optional: true, ValidateFunc: validation.StringInSlice(verify.Slice(names.Mode(\"\").Values()...), false)}",
		"h": "{Type: schema.TypeString, Optional: true, ValidateFunc: validation.StringInSlice(verify.Without(verify.Listed(), \"x\"), false)}",
		"i": "twice()",
		"j": "{Type: schema.TypeSet, Optional: true, Elem: &schema.Resource{SchemaFunc: func() map[string]*schema.Schema { return map[string]*schema.Schema{\"k\": {Type: schema.TypeInt, Required: true, ValidateFunc: validation.IntAtMost(3)}} }}}",
	}).Limits
	want := map[string][]Limit{
		"a":   {{Kind: "enum", Values: []string{"x", "y"}}},
		"b":   {{Kind: "enum", Values: []string{"x", "y"}, IgnoreCase: true}},
		"d":   {{Kind: "enum", Values: []string{"x", "y", "z"}}},
		"e":   {{Kind: "enum", Values: []string{"x", "y", "w"}}},
		"f":   {{Kind: "enum", Values: []string{"ON", "OFF"}, IgnoreCase: true}},
		"g":   {{Kind: "enum", Values: []string{"ON", "OFF"}}},
		"i":   {{Kind: "length_range", Min: 1, Max: 2}},
		"j.k": {{Kind: "integer_range", Min: math.MinInt64, Max: 3}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
