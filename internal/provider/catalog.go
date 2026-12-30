package provider

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"slices"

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
	pattern *regexp.Regexp
}

// Interval endpoints both matter to machine consumers, including zero.
func (c Constraint) MarshalJSON() ([]byte, error) {
	if c.Kind == "integer_range" {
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
	r.rules = doc.Resources
	r.provenance = doc.Provenance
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
				case "regex":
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

// Constraints returns the read-only constraints on a provider argument.
func (r *Registry) Constraints(resource, attribute string) []Constraint {
	if rules := r.rules[resource][attribute]; rules != nil {
		return rules
	}
	return []Constraint{}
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
	switch c.Kind {
	case "conflicts_with", "required_with":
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
		ds.fail("TFCK-V007", name, "Provider argument combination violates "+c.Kind+".")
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
	v, _ = v.Unmark()
	ty := cty.String
	if c.Kind == "integer_range" {
		ty = cty.Number
	}
	x, err := convert.Convert(v, ty)
	if err != nil {
		mismatch(name, ty, ds)
		return
	}
	if !x.IsKnown() {
		ds.deferCheck(name)
		return
	}
	var valid bool
	switch c.Kind {
	case "integer_range":
		n, accuracy := x.AsBigFloat().Int64()
		valid = accuracy == 0 && inRange(n, c.Min, c.Max)
	case "regex":
		valid = c.pattern.MatchString(x.AsString())
	case "enum":
		valid = slices.Contains(c.Values, x.AsString())
	}
	if !valid {
		ds.fail("TFCK-V007", name, "Value violates provider constraint "+c.Kind+".")
	}
}
