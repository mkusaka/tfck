package provider

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/zclconf/go-cty/cty"

	"github.com/mkusaka/tfck/internal/provider/source"
)

// The provider itself must reject each value that its source seems to rule out.
// TFCK_ORACLE_PROVIDER is the path of its executable and TFCK_ORACLE_ADDRESS
// its address and version, whose source "tfck init --provider-source" has read.
// Nothing is configured or planned, so this needs no credentials.
func TestLimitsMatchProvider(t *testing.T) {
	binary := os.Getenv("TFCK_ORACLE_PROVIDER")
	address, version, _ := strings.Cut(os.Getenv("TFCK_ORACLE_ADDRESS"), " ")
	if binary == "" {
		t.Skip("set TFCK_ORACLE_PROVIDER to ask a provider")
	}
	t.Setenv("TFCK_CACHE_DIR", os.Getenv("TFCK_ORACLE_CACHE"))
	types, _ := readReplacements(address, version)
	if types == nil {
		t.Fatal("the source of the provider has not been read")
	}
	client, schemas, _, err := startProvider(t.Context(), binary)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { client.close() }()
	ask := func(typ string, config cty.Value, ty cty.Type) (found []string, ok bool) {
		for _, d := range client.validate(t.Context(), typ, config, ty, true) {
			if d.Code == "TFCK-V009" {
				// Some providers crash if the rest of the configuration is missing.
				client.close()
				if client, _, _, err = startProvider(t.Context(), binary); err != nil {
					t.Fatal(err)
				}
				return nil, false
			}
			if d.Severity == "error" {
				found = append(found, fmt.Sprint(d.rpcPath, d.Message, d.Details))
			}
		}
		return found, true
	}
	rejected, skipped := 0, 0
	for typ, facts := range types {
		b := schemas[typ]
		if b == nil {
			continue
		}
		for path, limits := range facts.Limits {
			for _, c := range limits {
				bad, ok := outside(c)
				if !ok {
					skipped++
					continue
				}
				config, ok := only(b.ty, strings.Split(path, "."), bad)
				if !ok {
					skipped++
					continue
				}
				// Errors in a set name the set only, so compare them with those of an unset argument.
				unset, _ := only(b.ty, strings.Split(path, "."), cty.NullVal(bad.Type()))
				before, done := ask(typ, unset, b.ty)
				after, done2 := ask(typ, config, b.ty)
				if !done || !done2 {
					skipped++
				} else if slices.ContainsFunc(after, func(text string) bool { return !slices.Contains(before, text) }) {
					rejected++
				} else if slices.ContainsFunc(after, func(text string) bool { return strings.Contains(text, strconv.Quote(strings.Split(path, ".")[0])) }) {
					skipped++ // Another error there, such as the number of blocks, comes first.
				} else {
					t.Errorf("%s.%s accepts %#v, against %+v", typ, path, bad, c)
				}
			}
		}
	}
	t.Logf("%d limits confirmed, %d not tried", rejected, skipped)
	if rejected == 0 {
		t.Error("nothing was compared")
	}
}

// outside returns a value that a limit rules out.
func outside(c source.Limit) (cty.Value, bool) {
	switch c.Kind {
	case "enum":
		return cty.StringVal("no such value"), true
	case "integer_range":
		if c.Max < math.MaxInt32 {
			return cty.NumberIntVal(c.Max + 1), true
		}
		return cty.NumberIntVal(c.Min - 1), c.Min > math.MinInt32
	case "length_range":
		if c.Max < 1<<16 {
			return cty.StringVal(strings.Repeat("a", int(c.Max)+1)), true
		}
		return cty.StringVal(strings.Repeat("a", int(max(c.Min, 1)-1))), c.Min > 0
	case "regex":
		pattern := regexp.MustCompile(c.Pattern)
		for _, text := range []string{"", "\x01", "!", "a", "0", " a b "} {
			if !pattern.MatchString(text) {
				return cty.StringVal(text), true
			}
		}
	}
	return cty.NilVal, false
}

// only builds a configuration in which the value at a path is all that is set.
func only(ty cty.Type, path []string, v cty.Value) (cty.Value, bool) {
	if len(path) == 0 {
		if v.IsNull() {
			return cty.NullVal(ty), true
		}
		if v.Type() == ty {
			return v, true
		}
		if ty == cty.String && v.Type() == cty.Number {
			return cty.StringVal(v.AsBigFloat().Text('f', 0)), true
		}
		return cty.NilVal, false
	}
	switch {
	case ty.IsObjectType():
		if !ty.HasAttribute(path[0]) {
			return cty.NilVal, false
		}
		attrs := map[string]cty.Value{}
		for name, at := range ty.AttributeTypes() {
			switch {
			case name == path[0]:
				inner, ok := only(at, path[1:], v)
				if !ok {
					return cty.NilVal, false
				}
				attrs[name] = inner
			case at.IsListType() && at.ElementType().IsObjectType():
				attrs[name] = cty.ListValEmpty(at.ElementType())
			case at.IsSetType() && at.ElementType().IsObjectType():
				attrs[name] = cty.SetValEmpty(at.ElementType())
			default:
				attrs[name] = cty.NullVal(at)
			}
		}
		return cty.ObjectVal(attrs), true
	case ty.IsCollectionType():
		inner, ok := only(ty.ElementType(), path, v)
		switch {
		case !ok:
		case ty.IsListType():
			return cty.ListVal([]cty.Value{inner}), true
		case ty.IsSetType():
			return cty.SetVal([]cty.Value{inner}), true
		case ty.IsMapType():
			return cty.MapVal(map[string]cty.Value{"k": inner}), true
		}
	}
	return cty.NilVal, false
}
