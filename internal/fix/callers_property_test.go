package fix

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/analysis"
)

// A repair changes what a module returns. If its caller then fails for inputs
// for which it worked, addsError must notice. The inputs have more values than
// a message shows, and each combination is analyzed as literals to compare.
func TestAddsErrorProperty(t *testing.T) {
	envs := []string{"dev", "prod", "qa", "staging", "test"}
	const inputs = `variable "a" {
  type     = bool
  nullable = false
}
variable "env" {
  type     = string
  nullable = false
  validation {
    condition     = contains(["dev", "prod", "qa", "staging", "test"], var.env)
    error_message = "Unknown."
  }
}
`
	analyze := func(source string, cases bool) analysis.Report {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "main.tf"), []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
		r, err := analysis.Analyze(t.Context(), analysis.Options{Root: root, Cases: cases, IgnoreEnvironment: true})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	rounds, first := 40, 0
	if n, err := strconv.Atoi(os.Getenv("TFCK_PROPERTY_CASES")); err == nil {
		rounds = n
	}
	if n, err := strconv.Atoi(os.Getenv("TFCK_CROSSCHECK_SEED")); err == nil {
		first = n
	}
	harmful, refused := 0, 0
	for seed := first; seed < first+rounds; seed++ {
		g := rand.New(rand.NewPCG(uint64(seed), 3))
		pick := func(xs ...string) string { return xs[g.IntN(len(xs))] }
		var condition func(int) string
		condition = func(depth int) string {
			switch n := g.IntN(6); {
			case n == 0:
				return pick("", "!") + "var.a"
			case n == 1:
				return "var.env " + pick("==", "!=") + " RESULT"
			case n < 4 || depth == 0:
				var some []string
				for _, env := range envs {
					if g.IntN(5) > 0 {
						some = append(some, strconv.Quote(env))
					}
				}
				return "contains([" + strings.Join(append(some, "RESULT"), ", ") + "], var.env)"
			}
			return "(" + condition(depth-1) + pick(" && ", " || ") + condition(depth-1) + ")"
		}
		var outputs string
		for i := range 1 + g.IntN(3) {
			outputs += fmt.Sprintf("output \"o%d\" { value = %s%s }\n", i, condition(2), pick(" ? [][0] : 0", " ? tonumber(\"x\") : 0", " ? { k = 1 }[\"x\"] : 0"))
		}
		order := g.Perm(len(envs))
		from, to := envs[order[0]], envs[order[1]]
		with := func(result string) string { return strings.ReplaceAll(outputs, "RESULT", strconv.Quote(result)) }
		var added []string
		for _, env := range envs {
			for _, a := range []string{"true", "false"} {
				literal := strings.NewReplacer("var.env", strconv.Quote(env), "var.a", a)
				failed := map[string]bool{}
				for _, d := range analyze(literal.Replace(with(from)), false).Diagnostics {
					failed[d.Address] = true
				}
				for _, d := range analyze(literal.Replace(with(to)), false).Diagnostics {
					if d.Severity == "error" && !failed[d.Address] {
						added = append(added, d.Address+" for "+env+" and "+a)
					}
				}
			}
		}
		got := addsError(analyze(inputs+with(from), true), analyze(inputs+with(to), true), "../app")
		switch {
		case len(added) > 0 && !got:
			t.Errorf("seed %d: from %q to %q adds errors in %v\n%s", seed, from, to, added, outputs)
		case len(added) > 0:
			harmful++
		case got:
			refused++
		}
	}
	t.Logf("%d of %d changes add an error, and %d others are refused", harmful, rounds, refused)
	if harmful < rounds/10 {
		t.Error("too few harmful changes to compare")
	}
}
