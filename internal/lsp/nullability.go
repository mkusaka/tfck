package lsp

import (
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

// Retain declaration constraints separately. A converted cty object type
// drops optional flags, and a variable default does not constrain all callers.
type contract struct {
	constraint cty.Type
	defaults   *typeexpr.Defaults
	nullable   bool
	fallback   string
	marks      cty.ValueMarks
}

func (s *symbol) contractFromAttrs() {
	switch {
	case strings.HasPrefix(s.name, "var."):
		s.expr, s.typ = nil, cty.NilType
		variable(s.attrs, s)
	case strings.HasPrefix(s.name, "output."):
		s.expr, s.typ = nil, cty.NilType
		variable(s.attrs, s) // The lifetime flags and type annotation have the same meaning.
		if a := s.attrs["value"]; a != nil {
			s.expr = a.Expr
		}
	}
}

func variable(attrs hcl.Attributes, s *symbol) {
	c := &contract{nullable: true}
	s.contract = c
	if t := attrs["type"]; t != nil {
		if typ, defs, ds := typeexpr.TypeConstraintWithDefaults(t.Expr); !ds.HasErrors() {
			c.constraint = typ
			c.defaults = defs
			s.typ = typ.WithoutOptionalAttributesDeep()
		}
	}
	flag := func(name string) bool {
		attr := attrs[name]
		if attr == nil {
			return name == "nullable"
		}
		v, ds := attr.Expr.Value(nil)
		if !ds.HasErrors() {
			value, err := convert.Convert(v, cty.Bool)
			if err == nil && value.IsKnown() && !value.IsNull() {
				return value.True()
			}
		}
		// An incomplete editor buffer is not evidence that a mark was removed.
		return true
	}
	c.nullable = flag("nullable")
	for _, name := range []string{"sensitive", "ephemeral"} {
		if flag(name) {
			c.marks = cty.NewValueMarks(c.marks, name)
		}
	}
	if val := attrs["default"]; val != nil {
		s.expr = val.Expr
		v, ds := val.Expr.Value(nil)
		switch {
		case ds.HasErrors() || !v.IsKnown():
			c.fallback = "unknown"
		case v.IsNull():
			c.fallback = "null"
		default:
			c.fallback = "non-null"
		}
	}
}

func (c *contract) summary() string {
	if !c.nullable {
		switch c.fallback {
		case "non-null":
			return "non-null (nullable = false), explicit null uses the default"
		case "null":
			return "nullable = false, invalid null default"
		case "unknown":
			return "nullable = false, unresolved default"
		default:
			return "non-null (nullable = false), required input"
		}
	}
	switch c.fallback {
	case "non-null":
		return "nullable, explicit null overrides the default"
	case "null":
		return "nullable, null default"
	case "unknown":
		return "nullable, unresolved default"
	default:
		return "nullable, required input"
	}
}

func (m *module) metadata(path string) string {
	parts := strings.Split(path, ".")
	if len(parts) < 2 || parts[0] != "var" {
		return ""
	}
	s, ok := m.lookup("var." + parts[1])
	if !ok || s.contract == nil {
		return ""
	}
	c := s.contract
	if len(parts) == 2 {
		return c.summary()
	}
	typ, defs := c.constraint, c.defaults
	for i, k := range parts[2:] {
		if typ == cty.NilType {
			return ""
		}
		if typ.IsMapType() {
			typ = typ.ElementType()
			if defs != nil {
				defs = defs.Children[""]
			}
			continue
		}
		if !typ.IsObjectType() || !typ.HasAttribute(k) {
			return ""
		}
		if i == len(parts)-3 {
			if !typ.AttributeOptional(k) {
				return "required attribute, nullable"
			}
			if defs != nil {
				if d, ok := defs.DefaultValues[k]; ok && !d.IsNull() {
					return "optional, non-null when the parent exists, missing or null uses the default"
				}
			}
			return "optional, nullable, missing becomes null"
		}
		typ = typ.AttributeType(k)
		if defs != nil {
			defs = defs.Children[k]
		}
	}
	return ""
}
