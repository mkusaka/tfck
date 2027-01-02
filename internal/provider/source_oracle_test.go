package provider

import (
	"fmt"
	"maps"
	"math"
	"os"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"

	"github.com/mkusaka/tfck/internal/provider/source"
)

// The provider itself must reject each value that its source seems to rule out.
// TFCK_ORACLE_PROVIDER is the path of its executable and TFCK_ORACLE_ADDRESS
// its address and version, whose source "tfck init --provider-source" has read.
// Provider configuration uses ValidateProviderConfig (PrepareProviderConfig on
// protocol 5). Nothing is configured or planned, so this needs no credentials.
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
	rejected, skipped, lists := 0, 0, 0
	near := map[string]bool{} // Patterns that were tried with almost matching texts.
	for _, typ := range slices.Sorted(maps.Keys(types)) {
		facts := types[typ]
		beforeRejected, beforeSkipped := rejected, skipped
		b := schemas[typ]
		if b == nil {
			for _, limits := range facts.Limits {
				skipped += len(limits)
			}
			continue
		}
		for _, path := range facts.Integers {
			config, ok := only(b.ty, strings.Split(path, "."), cty.NumberFloatVal(1.5))
			if !ok {
				skipped++
				continue
			}
			unset, _ := only(b.ty, strings.Split(path, "."), cty.NullVal(cty.Number))
			before, done := ask(typ, unset, b.ty)
			after, done2 := ask(typ, config, b.ty)
			leaf := path[strings.LastIndex(path, ".")+1:]
			switch {
			case !done || !done2:
				skipped++
			case slices.ContainsFunc(after, func(text string) bool {
				return !slices.Contains(before, text) && (strings.Contains(text, leaf) || strings.Contains(text, "whole number") || strings.Contains(text, "is not an integer"))
			}):
				rejected++
			case slices.ContainsFunc(after, func(text string) bool { return strings.Contains(text, strconv.Quote(strings.Split(path, ".")[0])) }):
				skipped++ // Another error there comes first.
			default:
				t.Errorf("%s.%s accepts 1.5, which is no integer: %q", typ, path, after)
			}
		}
		for path, limits := range facts.Limits {
			for _, c := range limits {
				if c.Kind == "item_count" {
					elem := b.ty
					for name := range strings.SplitSeq(path, ".") {
						for elem.IsCollectionType() {
							elem = elem.ElementType()
						}
						if !elem.IsObjectType() || !elem.HasAttribute(name) {
							elem = cty.NilType
							break
						}
						elem = elem.AttributeType(name)
					}
					n := c.Min - 1
					if c.Max < 1000 {
						n = c.Max + 1
					}
					if elem == cty.NilType || !elem.IsCollectionType() || elem.ElementType() != cty.String || n < 0 {
						skipped++
						continue
					}
					var items []cty.Value
					for i := range n {
						items = append(items, cty.StringVal(fmt.Sprintf("v%d", i)))
					}
					value := cty.ListValEmpty(cty.String)
					if n > 0 {
						value = cty.ListVal(items)
					}
					value, err := convert.Convert(value, elem)
					config, ok := only(b.ty, strings.Split(path, "."), value)
					if err != nil || !ok {
						skipped++
						continue
					}
					unset, _ := only(b.ty, strings.Split(path, "."), cty.NullVal(elem))
					before, done := ask(typ, unset, b.ty)
					after, done2 := ask(typ, config, b.ty)
					leaf := path[strings.LastIndex(path, ".")+1:]
					switch {
					case !done || !done2:
						skipped++
					case slices.ContainsFunc(after, func(text string) bool {
						return !slices.Contains(before, text) && strings.Contains(text, leaf)
					}):
						rejected++
					case slices.ContainsFunc(after, func(text string) bool { return strings.Contains(text, strconv.Quote(strings.Split(path, ".")[0])) }):
						skipped++ // Another error there comes first.
					default:
						t.Errorf("%s.%s accepts %d items, against %+v: %q", typ, path, n, c, after)
					}
					continue
				}
				if c.Kind == "block_count" {
					var counts []int64
					if c.Optional && c.Min > 1 {
						counts = append(counts, 1)
					} else if !c.Optional && c.Min > 0 {
						counts = append(counts, c.Min-1)
					}
					if c.Max > 0 && c.Max < math.MaxInt64 {
						counts = append(counts, c.Max+1)
					}
					for _, n := range counts {
						config, ok := only(b.ty, strings.Split(path, "."), cty.NumberIntVal(n))
						if !ok {
							skipped++
							continue
						}
						found, done := ask(typ, config, b.ty)
						leaf := path[strings.LastIndex(path, ".")+1:]
						switch {
						case !done:
							skipped++
						case slices.ContainsFunc(found, func(text string) bool {
							return strings.Contains(text, strconv.Quote(leaf)+")Provider") || // Inside a set, only the text has the path.
								strings.Contains(text, "."+leaf+" list must") || strings.Contains(text, "."+leaf+" set must") || strings.Contains(text, "."+leaf+" must have a configuration value")
						}):
							rejected++
						case slices.ContainsFunc(found, func(text string) bool { return strings.Contains(text, " must contain at least ") }):
							skipped++ // A block around it comes first.
						default:
							t.Errorf("%s.%s accepts %d blocks, against %+v: %q", typ, path, n, c, found)
						}
					}
					continue
				}
				if len(c.Fields) > 0 {
					parts := strings.Split(path, ".")
					leaf := parts[len(parts)-1]
					parent := parts[:len(parts)-1]
					if c.Object {
						parent = parts
					}
					object := b
					for _, name := range parent {
						object = object.fields[name].nested
						if object == nil {
							break
						}
					}
					if object == nil {
						skipped++
						continue
					}
					names := append([]string{leaf}, c.Fields...)
					var tries [][]string
					if c.Object {
						switch c.Kind {
						case "exactly_one_of", "conflicts_with":
							tries = [][]string{c.Fields[:1]}
						case "required_with":
							tries = [][]string{nil}
						case "at_least_one_of":
							skipped++ // The object itself satisfies the validator.
						}
					} else {
						switch c.Kind {
						case "exactly_one_of":
							tries = [][]string{nil, names[:2]}
						case "at_least_one_of":
							tries = [][]string{nil}
						case "conflicts_with":
							tries = [][]string{names[:2]}
						case "required_with":
							tries = [][]string{c.Fields}
						}
					}
					for _, set := range tries {
						// An argument with an invalid value does not count as set.
						confirmed, known := false, false
						var found []string
						for _, text := range []string{"x", "arn:aws:iam::123456789012:role/x", "10.0.0.0/16", "2001:db8::/56", "{}", "2026-01-01T00:00:00Z"} {
							for _, number := range []int64{1, 20, 56} {
								if confirmed {
									break
								}
								value, ok := with(object, set, text, number)
								if !ok {
									continue
								}
								config, ok := only(b.ty, parent, value)
								if !ok {
									continue
								}
								errors, done := ask(typ, config, b.ty)
								known, found = known || done, errors
								confirmed = slices.ContainsFunc(errors, func(text string) bool {
									if len(parent) == 0 {
										return strings.Contains(text, path) && strings.Contains(text, c.Fields[0])
									}
									return strings.Contains(text, leaf) && strings.Contains(text, c.Fields[0]) && groupRejection(text, c.Kind)
								})
							}
						}
						switch {
						case confirmed:
							rejected++
						case !known, slices.ContainsFunc(found, func(text string) bool {
							if groupWalkBlocked(text, parent) {
								return true
							}
							return slices.ContainsFunc(set, func(name string) bool {
								if len(parent) == 0 {
									return strings.HasPrefix(text, "AttributeName("+strconv.Quote(name)+")")
								}
								return strings.HasPrefix(text, "AttributeName("+strconv.Quote(parent[0])+")") &&
									strings.Contains(text, "AttributeName("+strconv.Quote(name)+")")
							})
						}):
							skipped++ // Another error about the same argument comes first.
						default:
							t.Errorf("%s.%s accepts %q set, against %+v: %q", typ, path, set, c, found)
						}
					}
					continue
				}
				tries := []cty.Value{}
				if bad, ok := outside(c, limits); ok {
					tries = append(tries, bad)
				}
				if bad, ok := otherCase(c); ok {
					tries = append(tries, bad)
				}
				if c.Pattern == "duration" && (c.Min != 0 || c.Max != 0) {
					if c.Min != math.MinInt64 {
						tries = append(tries, cty.StringVal(time.Duration(c.Min-1).String()))
					}
					if c.Max != math.MaxInt64 {
						tries = append(tries, cty.StringVal(time.Duration(c.Max+1).String()))
					}
				}
				if len(tries) == 0 {
					skipped++
				}
				if c.Pattern == "CIDR network" {
					tries = append(tries, cty.StringVal("10.0.1.0/16"))
					if c.Max > 0 && c.Max < 32 {
						tries = append(tries, cty.StringVal(fmt.Sprintf("10.0.0.0/%d", c.Max+1)))
					}
					if c.Min > 9 {
						tries = append(tries, cty.StringVal(fmt.Sprintf("10.0.0.0/%d", c.Min-1)))
					}
				}
				if c.Pattern == "ARN" && len(c.Values) > 0 {
					pattern := regexp.MustCompile(c.Values[0])
					for _, text := range []string{"arn:aws:iam::123:role/a", "arn:aws:iam::1234567890123:role/a", "arn:aws:iam:nowhere:123456789012:role/a", "arn:aws:iam:us-east:123456789012:role/a", "arn:aw:iam::123456789012:role/a", "arn:AWS:iam::123456789012:role/a", "arn::iam::123456789012:role/a", "arn:aws:iam::123456789012:"} {
						if !pattern.MatchString(text) {
							tries = append(tries, cty.StringVal(text))
						}
					}
				}
				if c.Kind == "regex" && !near[c.Pattern] {
					near[c.Pattern] = true
					for _, text := range nearMisses(c, limits) {
						tries = append(tries, cty.StringVal(text))
					}
				}
				for _, bad := range tries {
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
					} else if leaf := path[strings.LastIndex(path, ".")+1:]; slices.ContainsFunc(after, func(text string) bool {
						// Some validators of the framework do not say which argument it is, but what it has.
						unplaced := bad.Type() == cty.String && !strings.Contains(text, "AttributeName(") && (strings.Contains(text, strconv.Quote(bad.AsString())) || c.Pattern == "duration" && strings.Contains(text, "duration"))
						return !slices.Contains(before, text) && (strings.Contains(text, leaf) || unplaced)
					}) {
						rejected++
						for _, text := range after {
							if c.Kind != "enum" || slices.Contains(before, text) || !permittedList.MatchString(text) {
								continue
							}
							lists++
							if extra := unlisted(c, text); len(extra) > 0 {
								t.Errorf("%s.%s also permits %q, against %+v", typ, path, extra, c)
							}
						}
					} else if slices.ContainsFunc(after, func(text string) bool { return strings.Contains(text, strconv.Quote(strings.Split(path, ".")[0])) }) {
						skipped++ // Another error there, such as the number of blocks, comes first.
					} else {
						t.Errorf("%s.%s accepts %#v, against %+v", typ, path, bad, c)
					}
				}
			}
		}
		if typ == configName {
			t.Logf("provider configuration: %d limits confirmed, %d not tried", rejected-beforeRejected, skipped-beforeSkipped)
		}
	}
	t.Logf("%d limits confirmed, %d not tried, %d lists compared", rejected, skipped, lists)
	if least, _ := strconv.Atoi(os.Getenv("TFCK_ORACLE_LEAST")); rejected < max(least, 1) {
		t.Errorf("fewer than %d limits confirmed", max(least, 1))
	}
}

func groupRejection(text, kind string) bool {
	switch kind {
	case "exactly_one_of":
		return strings.Contains(text, "one (and only one)") || strings.Contains(text, "one of `")
	case "at_least_one_of":
		return strings.Contains(text, "At least one attribute out of") || strings.Contains(text, "one of `")
	case "conflicts_with":
		return strings.Contains(text, "cannot be specified when") || strings.Contains(text, "conflicts with")
	case "required_with":
		return strings.Contains(text, "must be specified when") || strings.Contains(text, "all of `")
	}
	return false
}

var oracleAttribute = regexp.MustCompile(`AttributeName\("([^"]+)"\)`)

// An enclosing field can reject the configuration before validating its children.
func groupWalkBlocked(text string, parent []string) bool {
	path, detail, _ := strings.Cut(text, "Provider rejected this configuration.")
	if !strings.Contains(detail, " can only be set if ") &&
		!(strings.Contains(detail, "Missing required argument") && strings.Contains(detail, ": all of `")) {
		return false
	}
	names := oracleAttribute.FindAllStringSubmatch(path, -1)
	if len(names) == 0 || len(names) > len(parent) {
		return false
	}
	for i, name := range names {
		if name[1] != parent[i] {
			return false
		}
	}
	return true
}

var (
	permittedList = regexp.MustCompile(`(?i)one of:? ?\[([^\]]*)|valid values: \[([^\]]*)`)
	permittedItem = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
)

// unlisted returns what the provider's own message lists beyond the limit.
func unlisted(c source.Limit, text string) (out []string) {
	for _, m := range permittedList.FindAllStringSubmatch(text, -1) {
		for _, quoted := range permittedItem.FindAllString(m[1], -1) {
			item, err := strconv.Unquote(quoted)
			if err == nil && item != "" && !slices.ContainsFunc(c.Values, func(v string) bool { return v == item || c.IgnoreCase && strings.EqualFold(v, item) }) {
				out = append(out, item)
			}
		}
		for item := range strings.FieldsSeq(m[2]) { // Without quotes, and the last may be cut.
			if len(m[2]) < 800 && !slices.ContainsFunc(c.Values, func(v string) bool { return slices.Contains(strings.Fields(v), item) }) {
				out = append(out, item)
			}
		}
	}
	return out
}

// otherCase returns a listed value in the wrong case.
func otherCase(c source.Limit) (cty.Value, bool) {
	if c.Kind == "enum" && !c.IgnoreCase {
		for _, v := range c.Values {
			for _, text := range []string{strings.ToLower(v), strings.ToUpper(v)} {
				if !slices.Contains(c.Values, text) {
					return cty.StringVal(text), true
				}
			}
		}
	}
	return cty.NilVal, false
}

// outside returns a value that a limit rules out.
func outside(c source.Limit, all []source.Limit) (cty.Value, bool) {
	switch c.Kind {
	case "enum", "format":
		return cty.StringVal("no such value"), true
	case "integer_range", "number_range":
		if c.Max < math.MaxInt32 {
			return cty.NumberIntVal(c.Max + 1), true
		}
		return cty.NumberIntVal(c.Min - 1), c.Min > math.MinInt32
	case "length_range":
		if c.Max < 1<<16 {
			return cty.StringVal(strings.Repeat("a", int(c.Max)+1)), true
		}
		return cty.StringVal(strings.Repeat("a", int(max(c.Min, 1)-1))), c.Min > 0
	case "not_regex":
		pattern := regexp.MustCompile(c.Pattern)
		for _, text := range []string{"abc-", "-abc", "ab--cd", "abc.", ".abc", "_abc", "abc_", "ABC", "Abc", "123", "0abc", "aws/abc", "sg-abc", "d-abc", "xn--abc", "default", "deleted:user:a@example.com", "169.254.0.0/30", "   ", "...", "-", "a", "abc/", "/abc", "a//b"} {
			// Only this limit may be the reason for an error.
			if pattern.MatchString(text) && !slices.ContainsFunc(all, func(other source.Limit) bool {
				switch other.Kind {
				case "regex":
					return !regexp.MustCompile(other.Pattern).MatchString(text)
				case "length_range":
					return int64(len(text)) < other.Min || int64(len(text)) > other.Max
				case "not_regex":
					return other.Pattern != c.Pattern && regexp.MustCompile(other.Pattern).MatchString(text)
				}
				return false
			}) {
				return cty.StringVal(text), true
			}
		}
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

// nearMisses returns texts that a pattern barely rules out. A pattern that is
// too strict shows there, and not with a text that is plainly wrong.
func nearMisses(c source.Limit, all []source.Limit) (out []string) {
	pattern := regexp.MustCompile(c.Pattern)
	parsed, err := syntax.Parse(c.Pattern, syntax.Perl)
	if err != nil {
		return nil
	}
	text := sample(parsed)
	if text == "" || !pattern.MatchString(text) {
		return nil
	}
	for _, near := range []string{strings.ToUpper(text), strings.ToLower(text), strings.TrimPrefix(text, "/"), "/" + text, text + "/", text + "/x", strings.Replace(text, "/", "//", 1), text + "-", "-" + text, text + ".", "1" + text, text + "\n", text[:len(text)-1]} {
		if near != "" && !pattern.MatchString(near) && !slices.Contains(out, near) && !slices.ContainsFunc(all, func(other source.Limit) bool {
			return other.Kind == "length_range" && (int64(len(near)) < other.Min || int64(len(near)) > other.Max)
		}) {
			out = append(out, near)
		}
	}
	return out
}

// sample returns a short text for a pattern. The caller has to check it.
func sample(re *syntax.Regexp) string {
	switch re.Op {
	case syntax.OpLiteral:
		return string(re.Rune)
	case syntax.OpCharClass:
		for _, r := range "a1A" {
			for i := 0; i < len(re.Rune); i += 2 {
				if re.Rune[i] <= r && r <= re.Rune[i+1] {
					return string(r)
				}
			}
		}
		if len(re.Rune) > 0 {
			return string(re.Rune[0])
		}
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return "a"
	case syntax.OpCapture, syntax.OpPlus:
		return sample(re.Sub[0])
	case syntax.OpRepeat:
		return strings.Repeat(sample(re.Sub[0]), re.Min)
	case syntax.OpConcat:
		var out strings.Builder
		for _, sub := range re.Sub {
			out.WriteString(sample(sub))
		}
		return out.String()
	case syntax.OpAlternate:
		for _, sub := range re.Sub {
			if text := sample(sub); text != "" {
				return text
			}
		}
	}
	return ""
}

// only builds a configuration in which the value at a path is all that is set.
func only(ty cty.Type, path []string, v cty.Value) (cty.Value, bool) {
	if len(path) == 0 {
		if v.IsNull() {
			return cty.NullVal(ty), true
		}
		if v.Type() == cty.Number && (ty.IsListType() || ty.IsSetType()) && ty.ElementType().IsObjectType() {
			n, _ := v.AsBigFloat().Int64() // So many blocks without any argument.
			empty := blank(ty.ElementType(), "", cty.NilVal)
			switch {
			case n < 1 && ty.IsListType():
				return cty.ListValEmpty(ty.ElementType()), true
			case n < 1:
				return cty.SetValEmpty(ty.ElementType()), true
			case ty.IsListType():
				return cty.ListVal(slices.Repeat([]cty.Value{empty}, int(n))), true
			case n == 1:
				return cty.SetVal([]cty.Value{empty}), true
			}
			return cty.NilVal, false // A set drops equal blocks.
		}
		if ty.IsCollectionType() && ty.ElementType().IsPrimitiveType() { // One element.
			element, ok := only(ty.ElementType(), nil, v)
			switch {
			case !ok:
				return cty.NilVal, false
			case ty.IsListType():
				return cty.ListVal([]cty.Value{element}), true
			case ty.IsSetType():
				return cty.SetVal([]cty.Value{element}), true
			}
			return cty.MapVal(map[string]cty.Value{"k": element}), true
		}
		if v.Type().Equals(ty) {
			return v, true
		}
		if ty == cty.String && v.Type() == cty.Number {
			return cty.StringVal(v.AsBigFloat().Text('f', 0)), true
		}
		if !ty.IsCollectionType() || !v.Type().IsObjectType() {
			return cty.NilVal, false
		}
	}
	switch {
	case ty.IsObjectType():
		if !ty.HasAttribute(path[0]) {
			return cty.NilVal, false
		}
		inner, ok := only(ty.AttributeType(path[0]), path[1:], v)
		if !ok {
			return cty.NilVal, false
		}
		return blank(ty, path[0], inner), true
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

// blank builds an object of which one attribute is set at most.
func blank(ty cty.Type, name string, v cty.Value) cty.Value {
	attrs := map[string]cty.Value{}
	for n, at := range ty.AttributeTypes() {
		switch {
		case n == name:
			attrs[n] = v
		case at.IsListType() && at.ElementType().IsObjectType():
			attrs[n] = cty.ListValEmpty(at.ElementType())
		case at.IsSetType() && at.ElementType().IsObjectType():
			attrs[n] = cty.SetValEmpty(at.ElementType())
		default:
			attrs[n] = cty.NullVal(at)
		}
	}
	return cty.ObjectVal(attrs)
}

// with sets arguments of one object to one of the given values.
func with(b *block, names []string, text string, number int64) (cty.Value, bool) {
	ty := b.ty
	attrs := blank(ty, "", cty.NilVal).AsValueMap()
	for name, f := range b.fields {
		if !f.isBlock {
			attrs[name] = cty.NullVal(f.ty)
		}
	}
	for _, name := range names {
		if !ty.HasAttribute(name) {
			return cty.NilVal, false
		}
		at := ty.AttributeType(name)
		if f := b.fields[name]; f.nested != nil {
			switch {
			case at.IsListType():
				attrs[name] = cty.ListVal([]cty.Value{blank(at.ElementType(), "", cty.NilVal)})
			case at.IsSetType():
				attrs[name] = cty.SetVal([]cty.Value{blank(at.ElementType(), "", cty.NilVal)})
			case at.IsMapType():
				attrs[name] = cty.MapVal(map[string]cty.Value{"k": blank(at.ElementType(), "", cty.NilVal)})
			case at.IsObjectType():
				attrs[name] = blank(at, "", cty.NilVal)
			default:
				return cty.NilVal, false
			}
			continue
		}
		one := func(t cty.Type) cty.Value {
			switch t {
			case cty.String:
				return cty.StringVal(text)
			case cty.Number:
				return cty.NumberIntVal(number)
			case cty.Bool:
				return cty.True
			}
			return cty.NilVal
		}
		v := one(at)
		if at.IsCollectionType() {
			if e := one(at.ElementType()); e != cty.NilVal {
				switch {
				case at.IsListType():
					v = cty.ListVal([]cty.Value{e})
				case at.IsSetType():
					v = cty.SetVal([]cty.Value{e})
				default:
					v = cty.MapVal(map[string]cty.Value{"k": e})
				}
			}
		}
		if v == cty.NilVal {
			return cty.NilVal, false
		}
		attrs[name] = v
	}
	return cty.ObjectVal(attrs), true
}

func TestUnlisted(t *testing.T) {
	c := source.Limit{Kind: "enum", Values: []string{"a", "\t"}}
	for text, want := range map[string]int{
		`expected kind to be one of ["a" "\t"], got x`: 0,
		`expected kind to be one of ["a" "b"], got x`:  1,
		`Given Value: x Valid Values: [a b ]`:          1,
	} {
		if got := unlisted(c, text); len(got) != want {
			t.Errorf("%s: %q", text, got)
		}
	}
}
