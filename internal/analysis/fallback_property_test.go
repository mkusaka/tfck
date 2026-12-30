package analysis

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"testing/quick"
)

// Keep generated configurations in memory and replay failures identically.
func fallbackQuick(seed int64) *quick.Config {
	return &quick.Config{MaxCount: 48, Rand: rand.New(rand.NewSource(seed))}
}

type fallbackSignals struct{ tries, can int }

func inspectFallbacks(t *testing.T, opt Options, src string) fallbackSignals {
	t.Helper()
	opt.Files["main.tf"] = []byte(src)
	report := check(t, opt)
	if report.Errors > 0 {
		t.Fatalf("unexpected error in generated configuration: %+v", report.Diagnostics)
	}
	var got fallbackSignals
	for _, d := range report.Diagnostics {
		switch d.Code {
		case "TFCK_TRY":
			got.tries++
		case "TFCK_CAN":
			got.can++
		}
	}
	return got
}

// Strengthening a declared object from nullable to non-null preserves all
// established safety proofs. Appending uncertain alternatives to try cannot
// invalidate an already safe earlier argument.
func TestFallbackMonotonicity(t *testing.T) {
	opt := snapshot(t, "")
	property := func(suffix uint8, optional, strict, guarded bool) bool {
		opt.Strict = strict
		field := "number"
		if optional {
			field = "optional(number)"
		}
		source := func(nullable bool, length int) string {
			alternatives := strings.Repeat(`,var.lookup["dynamic"]`, length)
			attempt := "try(var.entry.value" + alternatives + ",0)"
			test := "can(var.entry.value)"
			if guarded {
				attempt = "var.entry != null ? " + attempt + " : 0"
				test = "var.entry != null ? " + test + " : false"
			}
			return fmt.Sprintf(`variable "entry" {
 type = object({value=%s})
 nullable = %t
}
variable "lookup" { type = map(number) }
output "attempt" { value = %s }
output "test" { value = %s }
`, field, nullable, attempt, test)
		}
		weak := inspectFallbacks(t, opt, source(true, 0))
		strong := inspectFallbacks(t, opt, source(false, 0))
		extended := inspectFallbacks(t, opt, source(false, 1+int(suffix%5)))
		expected := fallbackSignals{tries: 1, can: 1}
		return strong == expected && extended == strong &&
			((guarded && weak == strong) || (!guarded && weak == (fallbackSignals{})))
	}
	if e := quick.Check(property, fallbackQuick(1)); e != nil {
		t.Fatal(e)
	}
}

// A null guard proves existence of an object, never membership in a map or
// the shape of an unconstrained value. Swapping operands and reversing the
// conditional must preserve the result. A sibling remains unguarded.
func TestGuardedAccessProperty(t *testing.T) {
	opt := snapshot(t, "")
	property := func(shape uint8, reverse, swap, strict bool) bool {
		opt.Strict = strict
		kind := int(shape) % 3
		typ := []string{"object({value=number})", "map(number)", "any"}[kind]
		left, right := "var.entry", "null"
		if swap {
			left, right = right, left
		}
		branch := func(access, otherwise string) string {
			op := "!="
			if reverse {
				op = "=="
				access, otherwise = otherwise, access
			}
			return fmt.Sprintf("(%s %s %s) ? %s : %s", left, op, right, access, otherwise)
		}
		source := fmt.Sprintf(`variable "entry" { type = %s }
output "attempt" { value = %s }
output "test" { value = [%s,can(var.entry.value)] }
`, typ, branch("try(var.entry.value,0)", "0"), branch("can(var.entry.value)", "false"))
		got := inspectFallbacks(t, opt, source)
		if kind == 0 {
			return got == (fallbackSignals{tries: 1, can: 1})
		}
		return got == (fallbackSignals{})
	}
	if e := quick.Check(property, fallbackQuick(2)); e != nil {
		t.Fatal(e)
	}
}
