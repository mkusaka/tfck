package builtin

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"
)

// TestTerraformSamples calls every function with samples and with random
// changes of them, and compares the values and failures with Terraform. A
// comparison of partial with complete calls cannot find a function that is
// wrong in both. TFCK_CROSSCHECK=N multiplies the number of calls, and
// TFCK_CROSSCHECK_SEED starts elsewhere.
func TestTerraformSamples(t *testing.T) {
	bin := os.Getenv("TFCK_TERRAFORM")
	if bin == "" {
		t.Skip("set TFCK_TERRAFORM to the Terraform executable")
	}
	number := func(name string, or int) int {
		n, err := strconv.Atoi(os.Getenv(name))
		if err != nil {
			return or
		}
		return n
	}
	seed := uint64(number("TFCK_CROSSCHECK_SEED", 0))
	t.Logf("seed %d", seed)
	r := rand.New(rand.NewPCG(seed, 1))
	dir := t.TempDir()
	for name, text := range map[string]string{"input.txt": sampleTemplate, "a.txt": "a", "sub/b.txt": "b", "sub/[c].txt": "c"} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	functions := Functions(dir)
	ctx := &hcl.EvalContext{Functions: functions}
	// The others depend on the time, chance or machine, or receive expressions.
	skip := []string{"abspath", "bcrypt", "can", "convert", "ephemeralasnull", "nonsensitive", "pathexpand", "plantimestamp", "rsadecrypt", "sensitive", "templatestring", "timestamp", "try", "uuid"}
	var calls []string
	var want []any
	for _, name := range slices.Sorted(maps.Keys(functions)) { // The seed has to give the same calls.
		f := functions[name]
		if slices.Contains(skip, name) {
			continue
		}
		params := f.Params()
		for range 60 * number("TFCK_CROSSCHECK", 1) {
			count := len(params)
			if f.VarParam() != nil {
				count += r.IntN(3)
			}
			var args []string
			for i := range count {
				p := f.VarParam()
				if i < len(params) {
					p = &params[i]
				}
				pool := partialSamples(p.Type)
				if strings.HasPrefix(name, "file") || name == "templatefile" {
					pool = []value{cty.StringVal("input.txt"), cty.StringVal("."), cty.StringVal("sub"), cty.StringVal("absent")}
					if i == 1 && name == "fileset" {
						pool = []value{cty.StringVal("*"), cty.StringVal("**"), cty.StringVal("*.txt"), cty.StringVal("{a,b}.txt"), cty.StringVal("sub/*"), cty.StringVal("[ab].txt"), cty.StringVal("**/")}
					} else if i == 1 {
						pool = partialSamples(p.Type)
					}
				}
				v := pool[r.IntN(len(pool))]
				if i > 0 || !strings.HasPrefix(name, "file") && name != "templatefile" {
					v = changed(r, v)
				}
				if name == "fileset" { // File systems of macOS can find a name in another case.
					v = cty.StringVal(strings.ToLower(v.AsString()))
				}
				args = append(args, literal(v))
			}
			calls = append(calls, name+"("+strings.Join(args, ", ")+")")
		}
	}
	slices.Sort(calls)
	calls = slices.Compact(calls)
	for batch := range slices.Chunk(calls, 200) {
		full := make([]string, len(batch))
		for i, call := range batch {
			full[i] = "try(jsonencode([" + call + "]), \"fails\")"
		}
		want = append(want, answers(t, bin, dir, full)...)
	}
	unknown := 0
	for i, call := range calls {
		if want[i] == nil {
			t.Logf("no answer for %s", call)
			continue
		}
		x, ds := hclsyntax.ParseExpression([]byte(call), "case.tf", hcl.InitialPos)
		if ds.HasErrors() {
			t.Fatalf("%s: %v", call, ds)
		}
		v, ds := x.Value(ctx)
		got := "fails"
		if !ds.HasErrors() {
			v, _ = v.UnmarkDeep()
			if !v.IsWhollyKnown() {
				unknown++
				continue
			}
			encoded, err := functions["jsonencode"].Call([]value{cty.TupleVal([]value{v})})
			if err == nil { // Infinity has no JSON.
				got = encoded.AsString()
			}
		}
		var a, b any
		if got != want[i] && (json.Unmarshal([]byte(got), &a) != nil || json.Unmarshal([]byte(want[i].(string)), &b) != nil || !reflect.DeepEqual(a, b)) {
			t.Errorf("%s = %.200s, but Terraform says %.200s", call, got, want[i])
		}
	}
	t.Logf("%d calls, %d of them unknown", len(calls), unknown)
}

// answers splits a batch in which the console cannot print something, such as
// a value that Terraform does not know. Nil stands for that.
func answers(t *testing.T, bin, dir string, calls []string) []any {
	got, err := oracle(t, bin, dir, calls)
	if err == nil {
		return got
	}
	if len(calls) == 1 {
		return []any{nil}
	}
	half := len(calls) / 2
	return append(answers(t, bin, dir, calls[:half]), answers(t, bin, dir, calls[half:])...)
}

// changed returns half of the values as they are, and inserts, removes or
// replaces something in others.
func changed(r *rand.Rand, v value) value {
	if v.IsNull() || r.IntN(2) == 0 {
		return v
	}
	switch v.Type() {
	case str:
		text := []rune(v.AsString())
		for range 1 + r.IntN(3) {
			pieces := []string{"[", "]", "{", "}", "(", ")", "*", "**", "?", "!", "^", "-", "\\", "/", "%", ".", ",", ":", "$", "'", "\"", " ", "\n", "é", "0", "9", "a", "Z", "T", "h", "%s", "%5.2f", "..", "=", "+", "|", "<", "&"}
			at := r.IntN(len(text) + 1)
			end := min(len(text), at+r.IntN(2))
			text = slices.Concat(text[:at:at], []rune(pieces[r.IntN(len(pieces))]), text[end:])
		}
		return cty.StringVal(string(text))
	case num:
		return v.Add(cty.NumberIntVal(int64(r.IntN(41) - 20)))
	}
	return v
}

func literal(v value) string {
	text := strings.ReplaceAll(string(hclwrite.TokensForValue(v).Bytes()), "\n", " ") // The console reads lines.
	t := v.Type()
	if v.IsNull() || !t.IsCollectionType() {
		return text
	}
	name := map[bool]string{t.IsListType(): "list", t.IsSetType(): "set", t.IsMapType(): "map"}[true]
	element := t.ElementType().FriendlyNameForConstraint()
	if e := t.ElementType(); e.IsListType() {
		element = fmt.Sprintf("list(%s)", e.ElementType().FriendlyNameForConstraint())
	}
	return fmt.Sprintf("convert(%s, %s(%s))", text, name, element)
}
