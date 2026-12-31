package provider

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/zclconf/go-cty/cty"
)

// A provider schema has no field for permitted values, but descriptions often
// state them in a fixed form. Some of these are not even checked by the
// provider's own validation. Read only complete statements: a range or list
// that continues, has a unit or names an exception is left alone.
const documentedValue = "(?:`[^`\n]+`|\"[^\"\n]+\"|[A-Z][A-Z0-9_]+)"

var (
	documentedJSON  = regexp.MustCompile(`Possible values: \[("[^"\]]*"(?:, "[^"\]]*")*)\]`)
	documentedList  = regexp.MustCompile(`(?i:\b(?:possible|valid|allowed|accepted|supported) values(?: are)?:? )(` + documentedValue + `(?:(?:,? (?:and|or) |, )` + documentedValue + `)+)(?:\.(?:\s|$)|\s*$|\n)`)
	documentedToken = regexp.MustCompile("`[^`]+`|\"[^\"]*\"|[A-Z][A-Z0-9_]+")
	documentedRange = regexp.MustCompile("(?i)\\bbetween `?(-?(?:[0-9]{1,3}(?:,[0-9]{3})+|[0-9]+))`? and `?(-?(?:[0-9]{1,3}(?:,[0-9]{3})+|[0-9]+))`?")
	rangeEnd        = regexp.MustCompile(`(?i)^(?:$|\n|[.;)](?:\s|$)|,\s|,? \(?(?:both )?inclusive)`)
	rangeException  = regexp.MustCompile("(?i)exclusive|\\bor `?-?[0-9]|set (?:it )?to `?-?[0-9]|\\bexcept\\b|\\bfrom `?-?[0-9][0-9,]* to `?-?[0-9]|\\b0[0-9]")
)

func documentedConstraint(ty cty.Type, description string) *Constraint {
	switch ty {
	case cty.String:
		if !strings.Contains(description, "alues") {
			return nil
		}
		list := ""
		if m := documentedJSON.FindStringSubmatch(description); m != nil {
			list = m[1]
		} else if all := documentedList.FindAllStringSubmatch(description, 2); len(all) == 1 {
			list = all[0][1]
		}
		var values []string
		for _, token := range documentedToken.FindAllString(list, -1) {
			values = append(values, strings.Trim(token, "`\""))
		}
		if len(values) > 0 {
			return &Constraint{Kind: "enum", Values: values}
		}
	case cty.Number:
		if strings.Count(strings.ToLower(description), "between ") != 1 || rangeException.MatchString(description) {
			return nil
		}
		at := documentedRange.FindStringSubmatchIndex(description)
		if at == nil || !rangeEnd.MatchString(description[at[1]:]) {
			return nil
		}
		lower, err := strconv.ParseInt(strings.ReplaceAll(description[at[2]:at[3]], ",", ""), 10, 64)
		if err != nil {
			return nil
		}
		upper, err := strconv.ParseInt(strings.ReplaceAll(description[at[4]:at[5]], ",", ""), 10, 64)
		if err == nil && lower < upper {
			return &Constraint{Kind: "integer_range", Min: lower, Max: upper}
		}
	}
	return nil
}

// Documented returns constraints that the schema states in prose.
func (r *Registry) Documented(resource, attribute string) []Constraint {
	if b := r.schema(resource); b != nil {
		if c := b.fields[attribute].documented; c != nil {
			return []Constraint{*c}
		}
	}
	return nil
}

// checkDocumented warns rather than fails, since a description is no contract.
func (f field) checkDocumented(path string, v cty.Value, ds *diagnostics) {
	c := f.documented
	if c == nil || !v.IsKnown() || v.IsNull() {
		return
	}
	raw, _ := v.Unmark()
	valid := true
	switch {
	case c.Kind == "enum" && raw.Type() == cty.String:
		valid = raw.AsString() == ""
		for _, value := range c.Values {
			valid = valid || strings.EqualFold(value, raw.AsString())
		}
	case c.Kind == "integer_range" && raw.Type() == cty.Number:
		// Fractions between the endpoints are not this check's concern.
		valid = raw.GreaterThanOrEqualTo(cty.NumberIntVal(c.Min)).True() && raw.LessThanOrEqualTo(cty.NumberIntVal(c.Max)).True()
	}
	if !valid {
		*ds = append(*ds, Diagnostic{Code: "TFCK-V012", Severity: "warning", Attribute: path, Message: "The provider's description does not list this value.", Details: Details{Expected: c.Expectation(path), Actual: Display(v)}})
	}
}
