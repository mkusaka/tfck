package analysis

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// caseGenerator builds small typed modules. Most of them are wrong for some
// inputs: lookups miss keys, and instances exist only under a condition.
type caseGenerator struct {
	*rand.Rand
	locals, resources int
}

var caseEnvironments = []string{"dev", "stg", "prod"}

func (g *caseGenerator) word() string { return caseEnvironments[g.IntN(3)] }

func (g *caseGenerator) boolean(depth int) string {
	switch n := g.IntN(7); {
	case n == 0 || depth == 0:
		return "var.a"
	case n == 1:
		return "var.b"
	case n == 2:
		return "!" + g.boolean(0)
	case n == 3:
		return fmt.Sprintf("(%s && %s)", g.boolean(depth-1), g.boolean(depth-1))
	case n == 4:
		return fmt.Sprintf("(%s || %s)", g.boolean(depth-1), g.boolean(depth-1))
	default:
		return fmt.Sprintf("var.env == %q", g.word())
	}
}

func (g *caseGenerator) text(depth int) string {
	if depth == 0 {
		return []string{"var.env", fmt.Sprintf("%q", g.word())}[g.IntN(2)]
	}
	switch g.IntN(9) {
	case 0:
		if g.locals > 0 {
			return fmt.Sprintf("local.s%d", g.IntN(g.locals))
		}
	case 1:
		return fmt.Sprintf("(%s ? %s : %s)", g.boolean(1), g.text(depth-1), g.text(depth-1))
	case 2:
		var entries []string
		for _, env := range caseEnvironments {
			if g.IntN(4) > 0 {
				entries = append(entries, fmt.Sprintf("%s = %s", env, g.text(depth-1)))
			}
		}
		return fmt.Sprintf("{ %s }[var.env]", strings.Join(entries, ", "))
	case 3:
		if g.resources > 0 {
			return fmt.Sprintf("terraform_data.r%d[0].input", g.IntN(g.resources))
		}
	case 4:
		return fmt.Sprintf("try(%s, %q)", g.text(depth-1), g.word())
	case 5:
		return fmt.Sprintf("%s[0]", g.list(depth-1))
	case 6:
		return fmt.Sprintf("join(\"-\", %s)", g.list(depth-1))
	case 7:
		return fmt.Sprintf("module.child.out[%s]", g.text(0))
	}
	return g.text(0)
}

func (g *caseGenerator) list(depth int) string {
	switch n := g.IntN(4); {
	case n == 0 || depth == 0:
		return "var.names"
	case n == 1:
		return fmt.Sprintf("(%s ? [%s] : [])", g.boolean(1), g.text(depth-1))
	case n == 2:
		return fmt.Sprintf("[for x in %s : upper(x)]", g.list(depth-1))
	default:
		return fmt.Sprintf("[%s, %s]", g.text(depth-1), g.text(depth-1))
	}
}

const caseInputs = `variable "a" { type = bool }
variable "b" { type = bool }
variable "env" {
  type = string
  validation {
    condition     = contains(["dev", "stg", "prod"], var.env)
    error_message = "Choose an environment."
  }
}
variable "names" { type = list(string) }
module "child" {
  source = "./child"
  on     = var.a
}
`

const caseChild = `variable "on" { type = bool }
output "out" { value = var.on ? { dev = "1", stg = "2", prod = "3" } : { dev = "1", stg = "2", prod = "4" } }
`

func (g *caseGenerator) module() string {
	var b strings.Builder
	b.WriteString(caseInputs)
	for range 2 + g.IntN(4) {
		if g.IntN(2) == 0 {
			fmt.Fprintf(&b, "locals { s%d = %s }\n", g.locals, g.text(2))
			g.locals++
		} else {
			fmt.Fprintf(&b, "resource \"terraform_data\" \"r%d\" {\n  count = %s ? 1 : 0\n  input = %s\n}\n", g.resources, g.boolean(1), g.text(2))
			g.resources++
		}
	}
	fmt.Fprintf(&b, "output \"result\" { value = %s }\n", g.text(3))
	return b.String()
}

func (g *caseGenerator) inputs() map[string]string {
	return map[string]string{
		"a": fmt.Sprint(g.IntN(2) == 0), "b": fmt.Sprint(g.IntN(2) == 0), "env": fmt.Sprintf("%q", g.word()),
		"names": []string{"[]", `["x"]`, `["x", "y"]`}[g.IntN(3)],
	}
}

func variableFile(inputs map[string]string) []byte {
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(inputs)) {
		fmt.Fprintf(&b, "%s = %s\n", name, inputs[name])
	}
	return []byte(b.String())
}

func errorSites(ds []Diagnostic, keep func(Diagnostic) bool) map[Location]bool {
	sites := map[Location]bool{}
	for _, d := range ds {
		if keep(d) {
			sites[d.Range] = true
		}
	}
	return sites
}

// A finding for one value claims that every caller with this value fails. With
// a variable file that sets every input, the cases and a concrete run must
// agree on each failing expression.
func TestCaseProperties(t *testing.T) {
	t.Parallel()
	claims, agreements := 0, 0
	seeds := uint64(400)
	if raw := os.Getenv("TFCK_PROPERTY_CASES"); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 32)
		if err != nil {
			t.Fatal(err)
		}
		seeds = n
	}
	root, withFile := t.TempDir(), t.TempDir()
	for seed := range seeds {
		g := &caseGenerator{Rand: rand.New(rand.NewPCG(seed, 77))}
		opt := Options{Trace: true, Root: root, Files: map[string][]byte{"main.tf": []byte(g.module()), "child/main.tf": []byte(caseChild)}}
		concrete := func(inputs map[string]string) Report {
			o := opt
			o.Concrete, o.Vars, o.Files = true, []string{"case.inputs"}, maps.Clone(opt.Files)
			o.Files["case.inputs"] = variableFile(inputs)
			return check(t, o)
		}
		base := check(t, opt)
		o := opt
		o.Cases = true
		r := check(t, o)
		if r.Errors != base.Errors || r.Deferred != base.Deferred {
			t.Fatalf("seed %d: cases changed other findings", seed)
		}
		o.wholeCases = true
		if whole := check(t, o); !slices.EqualFunc(r.Diagnostics, whole.Diagnostics, func(a, b Diagnostic) bool { return a.ID == b.ID && a.Message == b.Message }) {
			t.Fatalf("seed %d: skipping declarations changed the findings\n%+v\n%+v\n%s", seed, r.Diagnostics, whole.Diagnostics, opt.Files["main.tf"])
		}
		o.wholeCases = false
		for _, d := range r.Diagnostics {
			_, labels, found := strings.Cut(d.Message, ", when var.")
			if !found {
				continue
			}
			for label := range strings.SplitSeq(labels, ", or when var.") {
				label, _, _ = strings.Cut(label, ", and in ")
				name, value, _ := strings.Cut(label, " is ")
				for range 4 {
					inputs := g.inputs()
					inputs[name] = value
					if concrete(inputs).Errors == 0 {
						t.Fatalf("seed %d: %s\nsucceeds with %v\n%s", seed, d.Message, inputs, opt.Files["main.tf"])
					}
					claims++
				}
			}
		}
		// The same inputs as a file in the root and as an explicit file.
		inputs := g.inputs()
		o.Root = withFile
		if err := os.WriteFile(filepath.Join(o.Root, "one.tfvars"), variableFile(inputs), 0600); err != nil {
			t.Fatal(err)
		}
		isError := func(d Diagnostic) bool { return d.Severity == "error" }
		want := errorSites(concrete(inputs).Diagnostics, isError)
		all := check(t, o)
		got := errorSites(all.Diagnostics, isError)
		maps.Copy(got, errorSites(all.Diagnostics, func(d Diagnostic) bool { return strings.Contains(d.Message, "using one.tfvars") }))
		if !maps.Equal(got, want) {
			t.Fatalf("seed %d with %v:\ncases %v\nconcrete %v\n%s", seed, inputs, got, want, opt.Files["main.tf"])
		}
		if len(want) > 0 {
			agreements++
		}
	}
	if uint64(claims) < seeds || uint64(agreements) < seeds/8 {
		t.Fatalf("weak generator: %d claims, %d failing variable files", claims, agreements)
	}
}

// A constant comparison must keep its result for every value of the type.
func TestCompareProperty(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 8))
	types := []string{"string", "number", "bool", "list(string)", "set(string)", "map(string)", "object({ k = optional(string) })", "list(object({ k = string }))"}
	constants := []string{`""`, `"5"`, "5", "true", "[]", "{}", `["a"]`, `{ k = "a" }`, "null"}
	samples := map[string][]string{
		"string": {`""`, `"5"`, `"true"`, "null"}, "number": {"5", "0", "null"}, "bool": {"true", "false", "null"},
		"list(string)": {"[]", `["a"]`, "null"}, "set(string)": {"[]", `["a"]`, "null"}, "map(string)": {"{}", `{ k = "a" }`, "null"},
		"object({ k = optional(string) })": {`{ k = null }`, `{ k = "a" }`, "null"}, "list(object({ k = string }))": {"[]", `[{ k = "a" }]`, "null"},
	}
	warned := 0
	for _, typ := range types {
		for _, constant := range constants {
			op := []string{"==", "!="}[r.IntN(2)]
			expr := fmt.Sprintf("var.x %s %s", op, constant)
			opt := snapshot(t, fmt.Sprintf("variable \"x\" { type = %s }\nlocals { v = %s }\n", typ, expr))
			always := cty.NilVal
			for _, d := range check(t, opt).Diagnostics {
				if d.Code == "TFCK_COMPARE" {
					always = cty.BoolVal(strings.HasSuffix(d.Message, "always true"))
				}
			}
			if always == cty.NilVal {
				continue
			}
			warned++
			for _, value := range samples[typ] {
				m := (&session{ctx: t.Context(), Options: snapshot(t, "").withShared(), seen: map[string]bool{}}).newModule(nil, ".", "", nil)
				parse := func(src string) hcl.Expression {
					e, ds := hclsyntax.ParseExpression([]byte(src), "x", hcl.InitialPos)
					if ds.HasErrors() {
						t.Fatal(ds)
					}
					return e
				}
				converted, ds := parse(fmt.Sprintf("convert(%s, %s)", value, typ)).Value(m.context(parse("1"), nil))
				if ds.HasErrors() {
					t.Fatal(typ, value, ds)
				}
				got, ds := parse(expr).Value(&hcl.EvalContext{Variables: bindings{"var": cty.ObjectVal(bindings{"x": converted})}})
				if ds.HasErrors() || !got.RawEquals(always) {
					t.Fatalf("%s with %s %s is %#v, reported as always %#v", expr, typ, value, got, always)
				}
			}
		}
	}
	if warned < 30 {
		t.Fatalf("only %d comparisons were reported", warned)
	}
}
