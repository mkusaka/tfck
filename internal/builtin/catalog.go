// Package builtin provides pure and partial evaluators for Terraform expressions.
package builtin

import (
	"errors"
	"maps"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/hcl/v2/ext/tryfunc"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	yaml "github.com/zclconf/go-cty-yaml"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
	s "github.com/zclconf/go-cty/cty/function/stdlib"
)

type value = cty.Value
type typ = cty.Type
type param = function.Parameter
type fn = function.Function

var (
	str     = cty.String
	num     = cty.Number
	boolean = cty.Bool
	dyn     = cty.DynamicPseudoType
	invalid = errors.New("invalid function argument")
)

func arg(t typ) param { return param{Name: "value", Type: t} }
func flexible() param {
	return param{Name: "value", Type: dyn, AllowNull: true, AllowUnknown: true, AllowDynamicType: true}
}
func fixed(rt typ, impl func([]value) (value, error), ts ...typ) fn {
	ps := make([]param, len(ts))
	for i, t := range ts {
		ps[i] = arg(t)
	}
	return function.New(&function.Spec{Params: ps, Type: function.StaticReturnType(rt), Impl: func(a []value, _ typ) (value, error) { return impl(a) }})
}
func unary(f func(string) string) fn {
	return fixed(str, func(a []value) (value, error) { return cty.StringVal(f(a[0].AsString())), nil }, str)
}
func predicate(f func(string, string) bool) fn {
	return fixed(boolean, func(a []value) (value, error) { return cty.BoolVal(f(a[0].AsString(), a[1].AsString())), nil }, str, str)
}
func unknown([]value) (value, error) { return cty.UnknownVal(str).RefineNotNull(), nil }
func deferred() fn                   { return fixed(str, unknown) }

// Functions returns an isolated evaluation environment. File access is disabled
// when root is empty. No function invokes Terraform or a provider.
func Functions(root string) map[string]fn {
	m := maps.Clone(base())
	files(m, root, ".", false, nil)
	return m
}

// Scope adds Terraform's explicit core namespace to the canonical functions.
func Scope(root string) map[string]fn {
	return ModuleScope(root, ".", nil)
}

// ModuleScope also permits reads inside the resolved module directory. It looks
// at each file once if reads is set.
func ModuleScope(root, dir string, reads *Reads) map[string]fn {
	m := maps.Clone(namespacedBase())
	files(m, root, dir, true, reads)
	return m
}

var namespacedBase = sync.OnceValue(func() map[string]fn { return withAliases(base()) })

func withAliases(m map[string]fn) map[string]fn {
	scoped := make(map[string]fn, 2*len(m))
	for name, f := range m {
		scoped[name] = f
		scoped["core::"+name] = f
	}
	return scoped
}

// cty functions are immutable. Only file and template operations close over
// the individual module root.
var base = sync.OnceValue(func() map[string]fn {
	m := maps.Clone(unchecked())
	for name, f := range m {
		m[name] = partial(name, f)
	}
	return m
})

var unchecked = sync.OnceValue(func() map[string]fn {
	m := map[string]fn{
		"abs":             s.AbsoluteFunc,
		"ceil":            s.CeilFunc,
		"chomp":           s.ChompFunc,
		"chunklist":       s.ChunklistFunc,
		"coalescelist":    s.CoalesceListFunc,
		"compact":         s.CompactFunc,
		"concat":          s.ConcatFunc,
		"contains":        s.ContainsFunc,
		"csvdecode":       s.CSVDecodeFunc,
		"distinct":        s.DistinctFunc,
		"element":         s.ElementFunc,
		"flatten":         s.FlattenFunc,
		"floor":           s.FloorFunc,
		"format":          s.FormatFunc,
		"formatdate":      s.FormatDateFunc,
		"formatlist":      s.FormatListFunc,
		"indent":          s.IndentFunc,
		"join":            s.JoinFunc,
		"jsondecode":      s.JSONDecodeFunc,
		"jsonencode":      s.JSONEncodeFunc,
		"keys":            s.KeysFunc,
		"log":             s.LogFunc,
		"lower":           s.LowerFunc,
		"max":             s.MaxFunc,
		"merge":           s.MergeFunc,
		"min":             s.MinFunc,
		"parseint":        s.ParseIntFunc,
		"pow":             s.PowFunc,
		"range":           s.RangeFunc,
		"regex":           s.RegexFunc,
		"regexall":        s.RegexAllFunc,
		"reverse":         s.ReverseListFunc,
		"setintersection": s.SetIntersectionFunc,
		"setproduct":      s.SetProductFunc,
		"setsubtract":     s.SetSubtractFunc,
		"setunion":        s.SetUnionFunc,
		"signum":          signum,
		"slice":           s.SliceFunc,
		"sort":            s.SortFunc,
		"split":           s.SplitFunc,
		"strrev":          s.ReverseFunc,
		"substr":          s.SubstrFunc,
		"timeadd":         s.TimeAddFunc,
		"title":           s.TitleFunc,
		"trim":            s.TrimFunc,
		"trimprefix":      s.TrimPrefixFunc,
		"trimspace":       s.TrimSpaceFunc,
		"trimsuffix":      s.TrimSuffixFunc,
		"upper":           s.UpperFunc,
		"values":          s.ValuesFunc,
		"zipmap":          s.ZipmapFunc,
		"can":             tryfunc.CanFunc,
		"try":             tryfunc.TryFunc,
		"convert":         typeexpr.ConvertFunc,
		"yamlencode":      yaml.YAMLEncodeFunc,
		"yamldecode":      yaml.YAMLDecodeFunc,
		"startswith":      predicate(strings.HasPrefix),
		"endswith":        predicate(strings.HasSuffix),
		"strcontains":     predicate(strings.Contains),
		"dirname":         unary(filepath.Dir),
		"basename":        unary(filepath.Base),
		"pathexpand": fixed(str, func(a []value) (value, error) {
			if strings.HasPrefix(a[0].AsString(), "~") {
				return unknown(a)
			}
			return a[0], nil
		}, str),
		"abspath": fixed(str, func(a []value) (value, error) {
			path := a[0].AsString()
			if !filepath.IsAbs(path) {
				// Terraform's working directory need not be the module root.
				return unknown(a)
			}
			return cty.StringVal(filepath.ToSlash(filepath.Clean(path))), nil
		}, str),
		"plantimestamp": deferred(),
		"timestamp":     deferred(),
		"uuid":          deferred(),
		"bcrypt":        bcryptShape(),
		"rsadecrypt":    rsaShape(),
		"replace": fixed(str, func(a []value) (value, error) {
			p := a[1].AsString()
			if len(p) > 1 && strings.HasPrefix(p, "/") && strings.HasSuffix(p, "/") {
				return s.RegexReplace(a[0], cty.StringVal(p[1:len(p)-1]), a[2])
			}
			return s.Replace(a[0], a[1], a[2])
		}, str, str, str),
		"timecmp": fixed(num, func(a []value) (value, error) {
			x, e := time.Parse(time.RFC3339, a[0].AsString())
			if e != nil {
				return cty.NilVal, invalid
			}
			y, e := time.Parse(time.RFC3339, a[1].AsString())
			if e != nil {
				return cty.NilVal, invalid
			}
			return cty.NumberIntVal(int64(x.Compare(y))), nil
		}, str, str),
	}
	collections(m)
	encodings(m)
	network(m)
	return m
})
