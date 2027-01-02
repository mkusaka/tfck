package source

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mkusaka/tfck/internal/testutil"
)

// TestGeneratedValidators writes random validators, runs them, and compares what
// they accept with the limits that are read from their source. A limit may
// leave out a rule, but must never reject a value that the validator accepts.
// TFCK_CROSSCHECK=N multiplies the number, TFCK_CROSSCHECK_SEED starts elsewhere.
func TestGeneratedValidators(t *testing.T) {
	number := func(name string, or int) int {
		n, err := strconv.Atoi(os.Getenv(name))
		if err != nil {
			return or
		}
		return n
	}
	seed := uint64(number("TFCK_CROSSCHECK_SEED", 0))
	t.Logf("seed %d", seed)
	g := &validatorGenerator{Rand: rand.New(rand.NewPCG(seed, 5))}
	// The reader leaves out source files that are too large.
	const batch = 4000
	for count := 400 * number("TFCK_CROSSCHECK", 1); count > 0; count -= batch {
		bodies := make([]string, min(count, batch))
		for i := range bodies {
			bodies[i] = g.body()
		}
		compareValidators(t, bodies)
	}
}

func compareValidators(t *testing.T, bodies []string) {
	t.Helper()
	count, accepted := len(bodies), runValidators(t, bodies)
	arguments, fields, functions := []string{}, "", ""
	for i, body := range bodies {
		name := fmt.Sprintf("f%d", i)
		arguments = append(arguments, name)
		fields += fmt.Sprintf("%q: {Type: schema.TypeString, Optional: true, ValidateFunc: %s},\n", name, name)
		functions += "func " + name + validatorSignature + body + "return\n}\n"
	}
	facts, partial, err := Read(t.Context(), testutil.SourceArchive(t, map[string]string{
		"go.mod":     "module example.com/provider\n",
		"s/thing.go": "package s\nimport (\"fmt\"; \"net\"; \"regexp\"; \"strings\"; \"time\")\nvar _ = \"x_thing\"\n" + validatorNames + functions + "var _ = map[string]*schema.Schema{\n" + fields + "}\n",
	}), map[string][]string{"x_thing": arguments}, nil)
	if err != nil || partial {
		t.Fatal("the source was not read completely: ", err)
	}
	read, exact := 0, 0
	for i, body := range bodies {
		limits := facts["x_thing"].Limits[arguments[i]]
		if len(limits) > 0 {
			read++
		}
		same := true
		for j, value := range validatorSamples {
			rejectedBy := slices.IndexFunc(limits, func(l Limit) bool { return !permits(t, l, value) })
			if rejectedBy >= 0 && accepted[i][j] {
				t.Errorf("%+v rejects %q, which this accepts:\n%s", limits[rejectedBy], value, body)
				break
			}
			same = same && (rejectedBy < 0) == accepted[i][j]
		}
		if same && len(limits) > 0 {
			exact++
		}
	}
	t.Logf("%d validators, limits read from %d, exact for all samples in %d", count, read, exact)
	if read < count/5 {
		t.Errorf("limits were read from only %d of %d validators", read, count)
	}
}

const (
	validatorSignature = "(v interface{}, k string) (ws []string, errors []error) {\n"
	validatorNames     = "var strict = false\nvar name = regexp.MustCompile(\"^[a-c]+$\")\nconst shortest = 2\n"
	validatorFailure   = "errors = append(errors, fmt.Errorf(\"no\"))\n"
)

var validatorSamples = []string{"", " ", "a", "b", "ab", "abc", "abcd", "abcde", "abcdefgh", "A", "AB", "x", "x-", "-x", "a-b", "a.b", ".", "1", "12", "a1", " a ", "a ", "ab\n", "é", "éé", "10.0.0.0/8", "10.0.0.1/8", "1h", "7d", "xx", "aXc"}

type validatorGenerator struct {
	*rand.Rand
	locals int
}

func (g *validatorGenerator) pick(options ...string) string { return options[g.IntN(len(options))] }

func (g *validatorGenerator) pattern() string {
	return g.pick("\"^a\"", "\"^[a-z]+$\"", "\"[0-9]\"", "\"-$\"", "`^.{2,4}$`", "`^$|^a`")
}

// condition returns a boolean expression about the text in value.
func (g *validatorGenerator) condition(depth int) string {
	size := strconv.Itoa(g.IntN(5))
	switch n := g.IntN(13); {
	case n < 2:
		return "len(value) " + g.pick("<", "<=", ">", ">=", "==", "!=") + " " + g.pick(size, size, "shortest")
	case n < 3:
		return size + " " + g.pick("<", "<=", ">", ">=") + " len(value)"
	case n < 4:
		return "value " + g.pick("==", "!=") + " " + g.pick("\"\"", "\"a\"", "\"ab\"")
	case n < 6:
		return g.pick("", "!") + "strings." + g.pick("HasPrefix", "HasSuffix", "Contains") + "(value, " + g.pick("\"a\"", "\"-\"", "\".\"") + ")"
	case n < 8:
		return g.pick("", "!", "!") + g.pick("name", "regexp.MustCompile("+g.pattern()+")") + ".MatchString(value)"
	case n < 9:
		return g.pick("strict", "!strict", "k == \"x\"")
	case depth == 0:
		return "value == \"\""
	case n < 10:
		return "!(" + g.condition(depth-1) + ")"
	case n < 11:
		return "(" + g.condition(depth-1) + ")"
	}
	return g.condition(depth-1) + g.pick(" && ", " || ", " || ") + g.condition(depth-1)
}

// block returns what happens if a condition holds.
func (g *validatorGenerator) block(depth int) string {
	switch n := g.IntN(12); {
	case n < 5:
		return validatorFailure
	case n < 8:
		return validatorFailure + "return\n"
	case n < 9:
		return "return\n"
	case n < 10:
		return "ws = append(ws, \"old\")\n"
	case n < 11:
		return "return ws, []error{fmt.Errorf(\"no\")}\n"
	case depth == 0:
		return ""
	}
	return g.statement(depth - 1)
}

func (g *validatorGenerator) statement(depth int) string {
	g.locals++
	local := "x" + strconv.Itoa(g.locals)
	switch n := g.IntN(20); {
	case n < 1:
		return "value = strings." + g.pick("TrimSpace(value)", "ToLower(value)", "TrimPrefix(value, \"a\")") + "\n"
	case n < 3:
		return local + " := " + g.pick("name.MatchString(value)", "regexp.MustCompile("+g.pattern()+").MatchString(value)") + "\nif " + g.pick("", "!") + local + " {\n" + g.block(depth) + "}\n"
	case n < 4:
		return local + " := " + g.pattern() + "\n" + g.pick("", local+" = \"b\"\n") + "if !regexp.MustCompile(" + local + ").MatchString(value) {\n" + g.block(depth) + "}\n"
	case n < 6:
		return "if " + g.pick("_, _, err := net.ParseCIDR(value)", "_, err := time.ParseDuration(value)") + "; err " + g.pick("!=", "!=", "==") + " nil {\n" + g.block(depth) + "}\n"
	case n < 7:
		return "switch value {\ncase \"a\", \"ab\":\n" + g.block(depth) + g.pick("", "default:\n"+g.block(depth)) + "}\n"
	}
	out := "if " + g.condition(2) + " {\n" + g.block(depth) + "}"
	for g.IntN(4) == 0 {
		out += " else if " + g.condition(1) + " {\n" + g.block(depth) + "}"
	}
	if g.IntN(5) == 0 {
		out += " else {\n" + g.block(depth) + "}"
	}
	return out + "\n"
}

func (g *validatorGenerator) body() string {
	out := g.pick("value := v.(string)\n", "value, ok := v.(string)\nif !ok {\n"+validatorFailure+"return\n}\n")
	for range 1 + g.IntN(3) {
		out += g.statement(1)
	}
	return out
}

// runValidators compiles the validators and returns which samples each accepts.
func runValidators(t *testing.T, bodies []string) (accepted [][]bool) {
	t.Helper()
	var src strings.Builder
	src.WriteString("package main\nimport (\"encoding/json\"; \"fmt\"; \"net\"; \"os\"; \"regexp\"; \"strings\"; \"time\")\nvar _ = net.ParseCIDR\nvar _ = time.ParseDuration\nvar _ = strings.Contains\nvar _ = fmt.Errorf\nvar _ = regexp.MustCompile\n" + validatorNames)
	src.WriteString("var all = []func(interface{}, string) ([]string, []error){\n")
	for _, body := range bodies {
		// Only Go minds if a generated body does not use value.
		src.WriteString("func" + validatorSignature + strings.Replace(body, "v.(string)\n", "v.(string)\n_ = value\n", 1) + "return\n},\n")
	}
	fmt.Fprintf(&src, "}\nfunc main() {\nvar out [][]bool\nfor _, f := range all {\nvar row []bool\nfor _, s := range %#v {\n_, errs := f(s, \"name\")\nrow = append(row, len(errs) == 0)\n}\nout = append(out, row)\n}\njson.NewEncoder(os.Stdout).Encode(out)\n}\n", validatorSamples)
	file := filepath.Join(t.TempDir(), "main.go")
	if err := os.WriteFile(file, []byte(src.String()), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), "go", "run", file).Output()
	if err != nil {
		detail := ""
		if exit, ok := err.(*exec.ExitError); ok {
			detail = string(exit.Stderr)
		}
		t.Fatalf("generated validators do not run: %v\n%.2000s", err, detail)
	}
	if err := json.Unmarshal(out, &accepted); err != nil || len(accepted) != len(bodies) {
		t.Fatalf("%d results: %v", len(accepted), err)
	}
	return accepted
}

func permits(t *testing.T, l Limit, value string) bool {
	t.Helper()
	if l.Optional && value == "" {
		return true
	}
	switch l.Kind {
	case "regex":
		return regexp.MustCompile(l.Pattern).MatchString(value)
	case "not_regex":
		return !regexp.MustCompile(l.Pattern).MatchString(value)
	case "length_range":
		return int64(len(value)) >= l.Min && int64(len(value)) <= l.Max
	case "enum":
		return slices.Contains(l.Values, value) || l.IgnoreCase && slices.ContainsFunc(l.Values, func(v string) bool { return strings.EqualFold(v, value) })
	case "format":
		switch l.Pattern {
		case "duration":
			_, err := time.ParseDuration(value)
			return err == nil
		case "CIDR block":
			_, _, err := net.ParseCIDR(value)
			return err == nil
		}
	}
	t.Fatalf("unexpected limit %+v", l)
	return false
}
