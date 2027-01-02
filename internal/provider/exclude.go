package provider

import (
	"regexp/syntax"
	"strings"
)

// Excludes reports whether no value that has accepted satisfies wants, apart
// from an empty string. It knows few pairs of rules: a list of values, and a
// pattern whose characters lack one that a format needs.
func Excludes(has, wants []Constraint) (reason, wanted Constraint, ok bool) {
	for _, a := range has {
		for _, b := range wants {
			if len(a.Fields)+len(b.Fields) == 0 && a.excludes(b) {
				return a, b, true
			}
		}
	}
	return Constraint{}, Constraint{}, false
}

func (c Constraint) excludes(other Constraint) bool {
	if c.Kind == "enum" {
		for _, v := range c.Values {
			if v != "" && other.permitsText(v) {
				return false
			}
		}
		return len(c.Values) > 0
	}
	if c.Kind != "regex" || other.Kind != "format" {
		return false
	}
	needed := map[string]rune{"ARN": ':', "URL": ':', "RFC 3339 time": ':', "CIDR block": '/'}[other.Pattern]
	if needed == 0 {
		return false
	}
	re, err := syntax.Parse(c.Pattern, syntax.Perl)
	return err == nil && whole(re) && lacks(re, needed)
}

func (c Constraint) permitsText(text string) bool {
	switch c.Kind {
	case "enum":
		return c.lists(text)
	case "regex":
		return c.pattern == nil || c.pattern.MatchString(text)
	case "not_regex":
		return c.pattern == nil || !c.pattern.MatchString(text)
	case "format":
		return c.formatted(text)
	case "length_range":
		return inRange(int64(len(text)), c.Min, c.Max)
	}
	return true
}

// whole reports whether a pattern describes the text from its start to its end.
func whole(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpCapture:
		return whole(re.Sub[0])
	case syntax.OpAlternate:
		for _, sub := range re.Sub {
			if !whole(sub) {
				return false
			}
		}
		return true
	case syntax.OpConcat:
		return re.Sub[0].Op == syntax.OpBeginText && re.Sub[len(re.Sub)-1].Op == syntax.OpEndText
	}
	return false
}

// lacks reports whether no part of a pattern matches a character.
func lacks(re *syntax.Regexp, r rune) bool {
	switch re.Op {
	case syntax.OpLiteral:
		return !strings.ContainsRune(string(re.Rune), r)
	case syntax.OpCharClass:
		for i := 0; i < len(re.Rune); i += 2 {
			if re.Rune[i] <= r && r <= re.Rune[i+1] {
				return false
			}
		}
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return false
	}
	for _, sub := range re.Sub {
		if !lacks(sub, r) {
			return false
		}
	}
	return true
}

// HasAttribute reports whether references can read a name from a type.
func (r *Registry) HasAttribute(resource, name string) bool {
	_, ok := r.field(resource, name)
	return ok
}
