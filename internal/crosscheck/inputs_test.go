package crosscheck

import (
	"fmt"
	"maps"
	"math/rand"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/analysis"
)

// An expression over inputs with few values, though more than a message shows, whose every combination Terraform
// can evaluate. tfck does not know the values, and must be right about all.
type inputCase struct {
	inputs []string // By name, such as a or env.
	expr   string
	guard  string // Only evaluated if this holds.
	holder string // What the guard is a condition of, with %s for both.
}

// Where an author makes sure that an expression is only evaluated if it works.
var inputHolders = []string{
	"output \"o\" { value = %s ? %s : 0 }\n",
	"resource \"terraform_data\" \"o\" {\n  count = %s ? 1 : 0\n  input = %s\n}\n",
	"locals { on = %s }\nresource \"terraform_data\" \"o\" {\n  for_each = toset(local.on ? [\"x\"] : [])\n  input = %s\n}\n",
	"module \"m\" {\n  source = \"./m\"\n  count = %s ? 1 : 0\n  x = %s\n}\n",
}

var inputValues = map[string][]string{"a": {"true", "false"}, "b": {"true", "false"}, "c": {"true", "false"}, "env": {`"dev"`, `"prod"`, `"qa"`, `"stage"`, `"test"`}}

func inputDeclaration(name string) string {
	if name == "env" {
		return "variable \"env\" {\n  type = string\n  nullable = false\n  validation {\n    condition = contains([\"dev\", \"prod\", \"qa\", \"stage\", \"test\"], var.env)\n    error_message = \"unknown\"\n  }\n}\n"
	}
	return "variable \"" + name + "\" {\n  type = bool\n  nullable = false\n}\n"
}

func inputGenerate(r *rand.Rand) inputCase {
	pick := func(xs ...string) string { return xs[r.Intn(len(xs))] }
	c := inputCase{inputs: [][]string{{"a"}, {"env"}, {"a", "b"}, {"a", "env"}, {"a", "b", "c"}}[r.Intn(5)]}
	var condition func(depth int) string
	condition = func(depth int) string {
		if depth == 0 || r.Intn(3) == 0 {
			name := pick(c.inputs...)
			if name == "env" {
				return "var.env " + pick("==", "!=") + " " + pick(`"dev"`, `"prod"`, `"test"`, `"other"`)
			}
			return pick("", "!") + "var." + name
		}
		return "(" + condition(depth-1) + pick(" && ", " || ") + condition(depth-1) + ")"
	}
	var value func(depth int) string
	value = func(depth int) string {
		if depth > 0 && r.Intn(2) == 0 {
			return "(" + condition(1) + " ? " + value(depth-1) + " : " + value(depth-1) + ")"
		}
		if slices.Contains(c.inputs, "env") && r.Intn(4) == 0 {
			return pick("{ dev = 1, prod = 2 }", "{ dev = 1, prod = 2, qa = 3, stage = 4 }") + "[var.env]"
		}
		on := condition(2)
		return pick("1", "[0, 1]["+on+" ? 0 : 2]", "{ k = 1 }["+on+` ? "k" : "x"]`, "tonumber("+on+` ? "1" : "x")`, "(1 + ("+on+" ? null : 1))", "length("+on+" ? null : [1])", "("+on+" ? [1] : [])[0]")
	}
	c.expr, c.guard = value(2), "true"
	if r.Intn(2) == 0 {
		c.guard, c.holder = condition(2), pick(inputHolders...)
	}
	return c
}

// combinations lists every choice of values, in the order of inputs.
func (c inputCase) combinations() []map[string]string {
	out := []map[string]string{{}}
	for _, name := range c.inputs {
		var next []map[string]string
		for _, chosen := range out {
			for _, v := range inputValues[name] {
				with := map[string]string{name: v}
				maps.Copy(with, chosen)
				next = append(next, with)
			}
		}
		out = next
	}
	return out
}

func TestTerraformInputs(t *testing.T) {
	o := diffNewOracle(t)
	n := 1
	if raw := os.Getenv("TFCK_CROSSCHECK"); raw != "" {
		n, _ = strconv.Atoi(raw)
	}
	missed, decided := 0, 0
	for round := range n {
		r := rand.New(rand.NewSource(int64(firstSeed(t)) + int64(round)))
		cases := make([]inputCase, 60)
		var all strings.Builder
		for i := range cases {
			cases[i] = inputGenerate(r)
			for k, chosen := range cases[i].combinations() {
				text := fmt.Sprintf("output \"o%d_%d\" { value = !(%s) || can(%s) }\n", i, k, cases[i].guard, cases[i].expr)
				for name, v := range chosen {
					text = strings.ReplaceAll(text, "var."+name, v)
				}
				all.WriteString(text)
			}
		}
		files := diffFiles{"main.tf": all.String()}
		dir := o.load(files)
		p := o.plan(dir, files, false, true)
		os.RemoveAll(dir)
		if !p.ok {
			t.Fatalf("Terraform rejects the generated expressions: %v", p.diags)
		}
		for i, c := range cases {
			fails := map[string]bool{}
			combinations := c.combinations()
			for k, chosen := range combinations {
				if string(p.Outputs[fmt.Sprintf("o%d_%d", i, k)].Value) == "false" {
					fails[fmt.Sprint(chosen)] = true
				}
			}
			source := ""
			for _, name := range c.inputs {
				source += inputDeclaration(name)
			}
			if c.guard == "true" {
				source += "output \"o\" { value = " + c.expr + " }\n"
			} else {
				source += fmt.Sprintf(c.holder, c.guard, c.expr)
			}
			root := o.load(diffFiles{"main.tf": source, "m/main.tf": "variable \"x\" {}\n"})
			report := o.analyze(analysis.Options{Root: root, Cases: true, IgnoreEnvironment: true})
			os.RemoveAll(root)
			failures := slices.DeleteFunc(slices.Clone(report.Diagnostics), func(d analysis.Diagnostic) bool {
				return d.Severity == "deferred" || d.Code != "TFCK_EXPRESSION" && d.Code != "TFCK_NULL_USE" && d.Code != "TFCK_KEY_COVERAGE"
			})
			switch {
			case len(fails) == 0 && len(failures) > 0:
				t.Errorf("seed %d: every combination works, but tfck reports %v\n%s", round, messages(failures), source)
			case len(fails) > 0 && len(failures) == 0:
				missed++
				if missed <= 5 {
					t.Logf("seed %d: tfck misses %v\n%s", round, fails, source)
				}
			case len(fails) > 0:
				decided++
			}
			for _, d := range failures {
				if d.Severity == "error" && d.Certainty == "definite" && len(fails) < len(combinations) {
					t.Errorf("seed %d: tfck reports a definite error, but only %v fail\n%s", round, fails, source)
				}
				message, _, _ := strings.Cut(d.Message, ", and in ")
				for label := range strings.SplitSeq(message, " when ") {
					if !strings.HasPrefix(label, "var.") {
						continue
					}
					label = strings.TrimSuffix(strings.TrimSuffix(label, ","), ", or")
					// Some combination with these values must fail.
					if !slices.ContainsFunc(combinations, func(chosen map[string]string) bool {
						for part := range strings.SplitSeq(label, " and ") {
							name, value, _ := strings.Cut(strings.TrimPrefix(part, "var."), " is ")
							if chosen[name] != value {
								return false
							}
						}
						return fails[fmt.Sprint(chosen)]
					}) {
						t.Errorf("seed %d: tfck says %q, but only %v fail\n%s", round, label, fails, source)
					}
				}
			}
		}
	}
	t.Logf("%d modules with a failing combination found, %d missed", decided, missed)
	if missed*9 > decided { // Three inputs at once are beyond the cases of tfck.
		t.Error("fewer than 90 percent found")
	}
}

func messages(ds []analysis.Diagnostic) (out []string) {
	for _, d := range ds {
		out = append(out, d.Code+" "+d.Severity+" "+d.Message)
	}
	return out
}
