package analysis

import (
	"math/rand/v2"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/builtin"
	"github.com/mkusaka/tfck/internal/marks"
	"github.com/zclconf/go-cty/cty"
)

// Inputs whose elements are sensitive, but whose size and keys are not known.
// A result that holds such an element for some inputs must keep the mark, and
// the mark must not be definite if it does so for none.
func TestValuesElementMarksFollowEvaluation(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 8))
	secret := func(s string) cty.Value { return cty.StringVal(s).Mark("sensitive") }
	keys := []string{"a", "b", "c"}
	assign := func() bindings {
		list, mapping := []cty.Value{}, map[string]cty.Value{}
		for range rng.IntN(3) + 1 {
			list = append(list, secret(keys[rng.IntN(3)]))
			mapping[keys[rng.IntN(3)]] = secret(keys[rng.IntN(3)])
		}
		return bindings{"l": cty.ListVal(list), "m": cty.MapVal(mapping), "k": cty.StringVal(keys[rng.IntN(3)]), "b": cty.BoolVal(rng.IntN(2) == 0)}
	}
	item := cty.UnknownVal(cty.String).Mark("sensitive")
	symbolic := bindings{
		"l": marks.WithElement(cty.UnknownVal(cty.List(cty.String)), item),
		"m": marks.WithElement(cty.UnknownVal(cty.Map(cty.String)), item),
		"k": cty.UnknownVal(cty.String), "b": cty.UnknownVal(cty.Bool),
	}
	var expr func(int) string
	expr = func(depth int) string {
		leaves := []string{"var.l", "var.m", "var.k", "var.b", `"a"`, `["a"]`, `{ a = "x" }`, "var.l[0]", `var.m["a"]`, "var.m.a", "var.m[var.k]", "var.l[*]"}
		if depth == 0 || rng.IntN(3) == 0 {
			return leaves[rng.IntN(len(leaves))]
		}
		sub := func() string { return expr(depth - 1) }
		switch rng.IntN(22) {
		case 0:
			return "(var.b ? " + sub() + " : " + sub() + ")"
		case 1:
			return "(" + []string{"true", "false"}[rng.IntN(2)] + " ? " + sub() + " : " + sub() + ")"
		case 2:
			return "[" + sub() + ", " + sub() + "]"
		case 3:
			return "{ x = " + sub() + ", y = " + sub() + " }"
		case 4:
			return "\"-${" + sub() + "}\""
		case 5:
			return "[for v in " + sub() + " : v]"
		case 6:
			return "[for v in " + sub() + " : upper(v)]"
		case 7:
			return "{ for k, v in " + sub() + " : k => v... }"
		case 8:
			return "upper(" + sub() + ")"
		case 9:
			return "concat(" + sub() + ", " + sub() + ")"
		case 10:
			return "merge(" + sub() + ", " + sub() + ")"
		case 11:
			return []string{"values", "keys", "tolist", "toset", "tomap"}[rng.IntN(5)] + "(" + sub() + ")"
		case 12:
			return "try(" + sub() + ", " + sub() + ")"
		case 13:
			return "(" + sub() + " == " + sub() + ")"
		case 14:
			return sub() + "[0]"
		case 15:
			return sub() + "[" + []string{`"a"`, "var.k", `"x"`}[rng.IntN(3)] + "]"
		case 16:
			return "join(\",\", " + sub() + ")"
		case 17:
			return "merge(" + sub() + ", { a = \"plain\" })[\"a\"]"
		case 18:
			return "[for v in " + sub() + " : \"n\" if v != \"a\"]"
		case 19:
			return "nonsensitive(" + sub() + ")"
		case 20:
			return "sensitive(" + sub() + ")"
		}
		return sub() + "[*]"
	}
	functions := builtin.Scope(t.TempDir())
	compared := 0
	for range 600 {
		src := expr(3)
		e, ds := hclsyntax.ParseExpression([]byte(src), "x.tf", hcl.InitialPos)
		if ds.HasErrors() {
			t.Fatal(src, ds)
		}
		m := &module{session: &session{ctx: t.Context(), Options: Options{syntaxMemo: &syntaxMemo{}}}, base: &hcl.EvalContext{Functions: functions}}
		ctx := &hcl.EvalContext{Functions: functions, Variables: bindings{"var": cty.ObjectVal(symbolic)}}
		v, ds := m.value(e, ctx, nil, 0, false)
		if ds.HasErrors() {
			continue
		}
		v = m.collectionValue(e, ctx, v, nil, 0, false)
		got := marks.Status(v, "sensitive")
		marked, evaluated := 0, 0
		var witness bindings
		for range 40 {
			vars := assign()
			c, ds := e.Value(&hcl.EvalContext{Functions: functions, Variables: bindings{"var": cty.ObjectVal(vars)}})
			if ds.HasErrors() {
				continue
			}
			evaluated++
			if _, found := c.UnmarkDeep(); len(found) > 0 {
				marked, witness = marked+1, vars
			}
		}
		if evaluated == 0 {
			continue
		}
		compared++
		// HCL gives up on a value of unknown type, as Terraform validate does.
		if got == "" && marked > 0 && !v.Type().HasDynamicTypes() {
			t.Errorf("%s: not marked, but sensitive with %#v", src, witness)
		}
		if got == "error" && marked == 0 {
			t.Errorf("%s: definitely sensitive, but never for a concrete input", src)
		}
		if t.Failed() {
			return
		}
	}
	if compared < 100 {
		t.Fatalf("only %d expressions were compared", compared)
	}
}
