package provider

import (
	"iter"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/agext/levenshtein"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// Details helps a reader repair a finding without another query. Every field
// is optional. Producers must leave out anything derived from a marked value.
type Details struct {
	Expected        string `json:"expected,omitempty"`
	Actual          string `json:"actual,omitempty"`
	Suggestion      string `json:"suggestion,omitempty"`
	ProviderMessage string `json:"provider_message,omitempty"`
}

// Names lists up to eight declared names and suggests a nearby spelling.
func Names(name string, candidates iter.Seq[string]) Details {
	var names []string
	for candidate := range candidates {
		if hclsyntax.ValidIdentifier(candidate) {
			names = append(names, candidate)
		}
	}
	slices.Sort(names)
	suggestion := Closest(name, names)
	if len(names) > 8 {
		names = append(names[:8], "...")
	}
	return Details{Expected: strings.Join(names, ", "), Suggestion: suggestion}
}

// Closest returns a nearby spelling from caller-validated declarations.
func Closest(name string, candidates []string) string {
	var suggestion string
	best, size := 3, utf8.RuneCountInString(name)
	for _, candidate := range candidates {
		if delta := size - utf8.RuneCountInString(candidate); delta < -best || delta > best {
			continue
		}
		dist := levenshtein.Distance(name, candidate, nil)
		if dist < best || dist == best && candidate < suggestion {
			best, suggestion = dist, candidate
		}
	}
	return suggestion
}

// TypeName renders the Terraform type syntax without disclosing arbitrary keys.
func TypeName(t cty.Type) string {
	return shape(t, 0)
}

func shape(t cty.Type, depth int) string {
	if depth > 6 {
		return "..."
	}
	switch {
	case t == cty.NilType:
		return ""
	case t == cty.DynamicPseudoType:
		return "any"
	case t.IsObjectType():
		attrs := t.AttributeTypes()
		var parts []string
		for _, key := range slices.Sorted(maps.Keys(attrs)) {
			name := key
			if !hclsyntax.ValidIdentifier(name) {
				name = "<redacted>"
			}
			parts = append(parts, name+"="+shape(attrs[key], depth+1))
		}
		return "object({" + strings.Join(parts, ", ") + "})"
	case t.IsTupleType():
		var parts []string
		for _, elem := range t.TupleElementTypes() {
			parts = append(parts, shape(elem, depth+1))
		}
		return "tuple([" + strings.Join(parts, ", ") + "])"
	case t.IsCollectionType():
		kind, _, _ := strings.Cut(t.FriendlyName(), " ")
		return kind + "(" + shape(t.ElementType(), depth+1) + ")"
	default:
		return t.FriendlyName()
	}
}

const displayLimit = 120

// Display renders a known primitive for a diagnostic. It returns an empty
// string for marked, unknown and structural values.
func Display(v cty.Value) string {
	if v == cty.NilVal || v.IsMarked() || !v.IsKnown() {
		return ""
	}
	if v.IsNull() {
		return "null"
	}
	switch v.Type() {
	case cty.String:
		s := v.AsString()
		if utf8.RuneCountInString(s) > displayLimit {
			s = string([]rune(s)[:displayLimit]) + "..."
		}
		return strconv.Quote(s)
	case cty.Number:
		return v.AsBigFloat().Text('g', -1)
	case cty.Bool:
		return strconv.FormatBool(v.True())
	}
	return ""
}
