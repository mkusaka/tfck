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
			if token[0] == '`' || token[0] == '"' {
				token = token[1 : len(token)-1]
			}
			values = append(values, token)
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
	if len(f.limits) > 0 && v.IsKnown() && !v.IsNull() {
		for _, c := range f.limits {
			start := len(*ds)
			c.check(path, map[string]cty.Value{path: v}, ds)
			if len(*ds) > start {
				if f.sensitive {
					(*ds)[start].Actual = ""
				}
				return
			}
		}
	}
	if t := v.Type(); len(f.elements) > 0 && (t.IsCollectionType() || t.IsTupleType()) && v.IsKnown() && !v.IsNull() {
		raw, outer := v.Unmark()
		for it := raw.ElementIterator(); it.Next(); {
			_, element := it.Element()
			if !element.IsKnown() {
				continue
			}
			for _, c := range f.elements {
				start := len(*ds)
				c.check(path, map[string]cty.Value{path: element.WithMarks(outer)}, ds)
				if len(*ds) > start {
					if f.sensitive {
						(*ds)[start].Actual = ""
					}
					return
				}
			}
		}
	}
	c := f.documented
	if c == nil || !v.IsKnown() || v.IsNull() {
		return
	}
	raw, _ := v.Unmark()
	if !c.Permits(raw) {
		*ds = append(*ds, Diagnostic{Code: "TFCK-V012", Severity: "warning", Attribute: path, Message: "The provider's description does not list this value.", Expected: c.Expectation(path), Actual: Display(v)})
	}
}

// Permits decides ranges and lists for a known value. It ignores case and an
// empty string, which often stands for an omitted value.
func (c Constraint) Permits(v cty.Value) bool {
	switch {
	case c.Kind == "enum" && v.Type() == cty.String:
		valid := v.AsString() == ""
		for _, value := range c.Values {
			valid = valid || strings.EqualFold(value, v.AsString())
		}
		return valid
	case (c.Kind == "integer_range" || c.Kind == "number_range") && v.Type() == cty.Number:
		// Fractions between the endpoints are not this check's concern.
		return v.GreaterThanOrEqualTo(cty.NumberIntVal(c.Min)).True() && v.LessThanOrEqualTo(cty.NumberIntVal(c.Max)).True()
	case c.Kind == "format" && v.Type() == cty.String:
		return v.AsString() == "" || c.formatted(v.AsString())
	case c.Kind == "regex" && c.pattern != nil && v.Type() == cty.String:
		return v.AsString() == "" || c.pattern.MatchString(v.AsString())
	case c.Kind == "not_regex" && c.pattern != nil && v.Type() == cty.String:
		return v.AsString() == "" || !c.pattern.MatchString(v.AsString())
	case c.Kind == "length_range" && v.Type() == cty.String:
		return v.AsString() == "" || inRange(int64(len(v.AsString())), c.Min, c.Max)
	}
	return true
}

func (r *Registry) field(resource, path string) (f field, ok bool) {
	b := r.schema(resource)
	for name := range strings.SplitSeq(path, ".") {
		if b == nil {
			return field{}, false
		}
		if f, ok = b.fields[name]; !ok {
			return field{}, false
		}
		b = f.nested
	}
	return f, ok
}

// FieldType returns the type of an argument at a path of block names.
func (r *Registry) FieldType(resource, path string) cty.Type {
	if f, ok := r.field(resource, path); ok {
		return f.ty
	}
	return cty.DynamicPseudoType
}

// ID describes the ID that a resource gets, as far as its source tells.
func (r *Registry) ID(resource string) []Constraint {
	if pattern := r.facts(qualifiedResource(resource)).ID; pattern != "" {
		return []Constraint{{Kind: "regex", Pattern: pattern}}
	}
	return nil
}

// Limits returns the reviewed or documented limits of an argument.
func (r *Registry) Limits(resource, path string) []Constraint {
	if !strings.Contains(path, ".") {
		if rules := r.Constraints(resource, path); len(rules) > 0 {
			return rules
		}
	}
	if f, ok := r.field(resource, path); ok && len(f.limits) > 0 && !f.sensitive {
		return f.limits
	}
	if f, ok := r.field(resource, path); ok && f.documented != nil && !f.sensitive {
		return []Constraint{*f.documented}
	}
	return nil
}
