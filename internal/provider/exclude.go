package provider

import (
	"regexp/syntax"
	"slices"
	"strings"
	"unicode"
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
	if c.Kind != "regex" {
		return false
	}
	var needed []rune
	switch other.Kind {
	case "format":
		if r := map[string]rune{"ARN": ':', "URL": ':', "RFC 3339 time": ':', "CIDR block": '/', "CIDR network": '/'}[other.Pattern]; r != 0 {
			needed = []rune{r}
		}
	case "regex":
		if re, err := syntax.Parse(strings.TrimPrefix(other.Pattern, "^$|"), syntax.Perl); err == nil { // Without the empty string.
			needed = needs(re)
		}
	}
	if other.Kind == "regex" && differentPaths(c.Pattern, other.Pattern) {
		return true
	}
	re, err := syntax.Parse(c.Pattern, syntax.Perl)
	return err == nil && whole(re) && slices.ContainsFunc(needed, func(r rune) bool { return lacks(re, r) })
}

// differentPaths reports whether two patterns for paths, such as
// ^/?groups/[^/]+/queues/[^/]+/?$, have no text in common.
func differentPaths(a, b string) bool {
	x, ok := segments(a)
	y, ok2 := segments(b)
	if !ok || !ok2 {
		return false
	}
	if len(x) != len(y) {
		return true
	}
	for i := range x {
		if x[i] != anySegment && y[i] != anySegment && !strings.EqualFold(x[i], y[i]) {
			return true
		}
	}
	return false
}

const anySegment = "\x00"

func segments(pattern string) ([]string, bool) {
	if inner, ok := strings.CutPrefix(pattern, "^$|(?:"); ok {
		pattern = strings.TrimSuffix(inner, ")")
	}
	pattern, ok := strings.CutPrefix(strings.Replace(pattern, "^(?i)", "^", 1), "^/?")
	pattern, ok2 := strings.CutSuffix(pattern, "/?$")
	if !ok || !ok2 {
		return nil, false
	}
	parts := strings.Split(strings.ReplaceAll(pattern, "[^/]+", anySegment), "/")
	for _, part := range parts {
		if re, err := syntax.Parse(part, syntax.Perl); err != nil || re.Op != syntax.OpLiteral {
			return nil, false
		}
	}
	return parts, true
}

// needs returns punctuation that each match of a pattern contains.
func needs(re *syntax.Regexp) (out []rune) {
	switch re.Op {
	case syntax.OpLiteral:
		for _, r := range re.Rune {
			if unicode.IsPunct(r) {
				out = append(out, r)
			}
		}
	case syntax.OpCapture, syntax.OpPlus:
		return needs(re.Sub[0])
	case syntax.OpConcat:
		for _, sub := range re.Sub {
			out = append(out, needs(sub)...)
		}
	case syntax.OpAlternate:
		first := true
		for _, sub := range re.Sub {
			if first {
				out, first = needs(sub), false
				continue
			}
			other := needs(sub)
			out = slices.DeleteFunc(out, func(r rune) bool { return !slices.Contains(other, r) })
		}
	}
	return out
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
// OtherKind returns the resource type that an argument is named after, such as
// aws_subnet for subnet_id, if the ID of the given type is a mistake there. The
// name alone has to decide, so a type with a word of that name, such as
// aws_default_subnet, and one that is deprecated do not count.
func (r *Registry) OtherKind(resource, argument, from string) string {
	argument = argument[strings.LastIndexByte(argument, '.')+1:]
	kind, ok := strings.CutSuffix(strings.TrimSuffix(argument, "s"), "_id")
	if !ok {
		return ""
	}
	address, typ := resourceParts(qualifiedResource(resource))
	other, given := resourceParts(qualifiedResource(from))
	typ, given = strings.TrimPrefix(typ, "data."), strings.TrimPrefix(given, "data.")
	prefix, _, _ := strings.Cut(typ, "_")
	if address != other || !strings.HasPrefix(given, prefix+"_") {
		return ""
	}
	// The name can have more words in front, as in source_security_group_id.
	want := prefix + "_" + kind
	b := r.declaredSchema(ResourceKey(address, want))
	for b == nil {
		if _, kind, ok = strings.Cut(kind, "_"); !ok {
			return ""
		}
		want = prefix + "_" + kind
		b = r.declaredSchema(ResourceKey(address, want))
	}
	if b.deprecated {
		return ""
	}
	words := strings.Split(given, "_")[1:]
	for _, word := range strings.Split(want, "_")[1:] {
		if slices.Contains(words, word) {
			return "" // Related, such as aws_kms_alias for kms_key_id.
		}
	}
	return want
}

func (r *Registry) HasAttribute(resource, name string) bool {
	_, ok := r.field(resource, name)
	return ok
}
