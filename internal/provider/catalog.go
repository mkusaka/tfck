package provider

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

type Constraint struct {
	Kind    string   `json:"kind"`
	Min     int64    `json:"min,omitempty"`
	Max     int64    `json:"max,omitempty"`
	Pattern string   `json:"pattern,omitempty"`
	Fields  []string `json:"fields,omitempty"`
	Values  []string `json:"values,omitempty"`
	// IgnoreCase applies to Values.
	IgnoreCase  bool `json:"ignore_case,omitempty"`
	pattern     *regexp.Regexp
	object      bool
	emptyPasses bool // An empty string has the right format.
}

// Interval endpoints both matter to machine consumers, including zero.
func (c Constraint) MarshalJSON() ([]byte, error) {
	if c.Kind == "integer_range" || c.Kind == "number_range" || c.Kind == "length_range" || c.Kind == "item_count" {
		return json.Marshal(struct {
			Kind string `json:"kind"`
			Min  int64  `json:"min"`
			Max  int64  `json:"max"`
		}{c.Kind, c.Min, c.Max})
	}
	type raw Constraint
	return json.Marshal(raw(c))
}

var invalidCatalog = errors.New("invalid provider constraint catalog")

func (r *Registry) loadCatalog(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return invalidCatalog
	}
	var doc catalog
	if decodeStrict(data, &doc) != nil || doc.Version != 1 || doc.validate() != nil {
		return invalidCatalog
	}
	if len(doc.Provenance) == 0 {
		r.rules = doc.Resources
		return nil
	}
	r.rules = make(resources, len(doc.Resources))
	r.provenance = make(map[string]origin, len(doc.Provenance))
	for name, src := range doc.Provenance {
		src.Provider = SourceAddress(src.Provider)
		if src.Provider == "" {
			return invalidCatalog
		}
		key := ResourceKey(src.Provider, name)
		r.rules[key], r.provenance[key] = doc.Resources[name], src
	}
	return nil
}

func decodeStrict(data []byte, out any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil || d.Decode(new(any)) != io.EOF {
		return invalidCatalog
	}
	return nil
}

func (doc catalog) validate() error {
	if doc.Resources == nil {
		return invalidCatalog
	}
	if doc.Provenance != nil {
		if len(doc.Provenance) != len(doc.Resources) {
			return invalidCatalog
		}
		for name := range doc.Resources {
			p := doc.Provenance[name]
			if !validSource(p.Provider, p.Version) || !digestRE.MatchString(p.SHA256) {
				return invalidCatalog
			}
		}
	}
	var err error
	for resource, group := range doc.Resources {
		if resource == "" {
			return invalidCatalog
		}
		for name, rules := range group {
			if name == "" {
				return invalidCatalog
			}
			for i := range rules {
				c := &rules[i]
				switch c.Kind {
				case "integer_range":
					if c.Min > c.Max || len(c.Fields) != 0 {
						return invalidCatalog
					}
				case "regex", "not_regex":
					c.pattern, err = regexp.Compile(c.Pattern)
					if err != nil || c.Pattern == "" || len(c.Fields) != 0 {
						return invalidCatalog
					}
				case "enum":
					if len(c.Values) == 0 || len(c.Fields) != 0 {
						return invalidCatalog
					}
				case "exactly_one_of", "conflicts_with", "at_least_one_of", "required_with":
					seen := map[string]bool{name: true}
					if len(c.Fields) == 0 {
						return invalidCatalog
					}
					for _, peer := range c.Fields {
						if seen[peer] || peer == "" {
							return invalidCatalog
						}
						seen[peer] = true
					}
				default:
					return invalidCatalog
				}
			}
		}
	}
	return nil
}

func (r *Registry) catalogKey(resource string) string {
	if len(r.provenance) > 0 {
		return qualifiedResource(resource)
	}
	_, name := resourceParts(resource)
	return name
}

// Constraints returns the read-only constraints on a provider argument.
func (r *Registry) Constraints(resource, attribute string) []Constraint {
	if rules := r.rules[r.catalogKey(resource)][attribute]; rules != nil {
		return rules
	}
	if f, ok := r.field(resource, attribute); ok && len(f.limits) > 0 && !f.sensitive {
		return f.limits
	}
	return []Constraint{}
}

func (c Constraint) lists(text string) bool {
	return slices.ContainsFunc(c.Values, func(value string) bool {
		return value == text || c.IgnoreCase && strings.EqualFold(value, text)
	})
}

func presence(x cty.Value) (definite, possible bool) {
	if x == cty.NilVal || x.IsNull() {
		return false, false
	}
	x, _ = x.Unmark()
	return x.IsKnown() || x.Range().DefinitelyNotNull(), true
}

func (c Constraint) checkGroup(name string, attrs map[string]cty.Value, ds *diagnostics) {
	definite, possible := presence(attrs[name])
	if c.object {
		// Object validators count the object itself, which is already present.
		definite, possible = true, true
	}
	known, upper := 0, 0
	for _, peer := range c.Fields {
		a, b := presence(attrs[peer])
		if a {
			known++
		}
		if b {
			upper++
		}
	}
	var bad, maybe bool
	switch {
	case c.object && c.Kind == "required_with":
		bad, maybe = upper < len(c.Fields), known < len(c.Fields)
	case c.Kind == "conflicts_with" || c.Kind == "required_with":
		bad, maybe = conditionalPresence(definite, possible, known, upper, c.Kind == "required_with")
	default:
		if definite {
			known++
		}
		if possible {
			upper++
		}
		bad, maybe = cardinality(known, upper, c.Kind == "exactly_one_of")
	}
	if bad {
		ds.fail("TFCK-V007", name, "Provider argument combination violates "+c.Kind+".", Details{Expected: c.Expectation(name), Actual: Display(attrs[name])})
	} else if maybe {
		ds.deferCheck(name)
	}
}

func (c Constraint) check(name string, attrs map[string]cty.Value, ds *diagnostics) {
	if len(c.Fields) > 0 {
		c.checkGroup(name, attrs, ds)
		return
	}
	v := attrs[name]
	if v == cty.NilVal || v.IsNull() {
		return
	}
	if c.Kind == "item_count" {
		raw, _ := v.Unmark()
		if t := raw.Type(); !raw.IsKnown() || !t.IsCollectionType() && !t.IsTupleType() {
			return
		}
		if n := raw.Length(); n.IsKnown() {
			if count, _ := n.AsBigFloat().Int64(); !inRange(count, c.Min, c.Max) {
				ds.fail("TFCK-V007", name, "Value violates provider constraint item_count.", Details{Expected: c.Expectation(name), Actual: fmt.Sprintf("%d items", count)})
			}
		}
		return
	}
	ty := cty.String
	if c.Kind == "integer_range" || c.Kind == "number_range" {
		ty = cty.Number
	}
	x, err := convert.Convert(v, ty)
	if err != nil {
		mismatch(name, ty, v, ds)
		return
	}
	if !x.IsKnown() {
		ds.deferCheck(name)
		return
	}
	x, _ = x.Unmark()
	var valid bool
	switch c.Kind {
	case "integer_range":
		n, accuracy := x.AsBigFloat().Int64()
		valid = accuracy == 0 && inRange(n, c.Min, c.Max)
	case "number_range":
		valid = c.Permits(x)
	case "format":
		valid = c.formatted(x.AsString())
	case "regex":
		valid = c.pattern.MatchString(x.AsString())
	case "not_regex":
		valid = !c.pattern.MatchString(x.AsString())
	case "enum":
		valid = c.lists(x.AsString())
	case "length_range":
		valid = inRange(int64(len(x.AsString())), c.Min, c.Max)
	}
	if !valid {
		ds.fail("TFCK-V007", name, "Value violates provider constraint "+c.Kind+".", Details{Expected: c.Expectation(name), Actual: Display(v)})
	}
}

// Expectation describes the constraint on the named argument.
func (c Constraint) Expectation(name string) string {
	switch c.Kind {
	case "integer_range", "number_range":
		number, _, _ := strings.Cut(c.Kind, "_")
		switch {
		case c.Min == math.MinInt64 && c.Max == math.MaxInt64:
			return "whole number"
		case c.Max == math.MaxInt64:
			return fmt.Sprintf("%s of at least %d", number, c.Min)
		case c.Min == math.MinInt64:
			return fmt.Sprintf("%s of at most %d", number, c.Max)
		}
		return fmt.Sprintf("%s between %d and %d", number, c.Min, c.Max)
	case "length_range":
		if c.Max == math.MaxInt64 {
			return fmt.Sprintf("at least %d characters", c.Min)
		}
		return fmt.Sprintf("%d to %d characters", c.Min, c.Max)
	case "item_count":
		switch {
		case c.Max == math.MaxInt64:
			return fmt.Sprintf("at least %d items", c.Min)
		case c.Min == 0:
			return fmt.Sprintf("at most %d items", c.Max)
		}
		return fmt.Sprintf("%d to %d items", c.Min, c.Max)
	case "format":
		return c.formatName()
	case "regex":
		return "string matching " + Display(cty.StringVal(c.Pattern))
	case "not_regex":
		return "string not matching " + Display(cty.StringVal(c.Pattern))
	case "enum":
		values := make([]string, len(c.Values))
		for i, v := range c.Values {
			values[i] = Display(cty.StringVal(v))
		}
		return "one of " + strings.Join(values, ", ")
	}
	names := append([]string{name}, c.Fields...)
	for i, field := range names {
		if !hclsyntax.ValidIdentifier(field) {
			names[i] = "<redacted>"
		}
	}
	peers := strings.Join(names[1:], ", ")
	switch c.Kind {
	case "exactly_one_of":
		return "exactly one of " + strings.Join(names, ", ")
	case "at_least_one_of":
		return "at least one of " + strings.Join(names, ", ")
	case "conflicts_with":
		return "do not set " + names[0] + " together with any of " + peers
	case "required_with":
		if c.object {
			return "set " + peers + " when " + names[0] + " is set"
		}
		return "set " + names[0] + " when any of these are set: " + peers
	}
	return ""
}
