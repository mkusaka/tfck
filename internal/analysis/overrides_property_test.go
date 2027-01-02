package analysis

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// declaration is one block in a form that a test can merge by hand, following
// the documented rules: arguments replace arguments, the blocks of a type
// replace all blocks of this type, and lifecycle merges by argument.
type declaration struct {
	header    string
	arguments map[string]string
	blocks    map[string][]string
	lifecycle map[string]string
}

func (d declaration) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s {\n", d.header)
	for _, k := range slices.Sorted(maps.Keys(d.arguments)) {
		fmt.Fprintf(&b, "  %s = %s\n", k, d.arguments[k])
	}
	for _, k := range slices.Sorted(maps.Keys(d.blocks)) {
		for _, body := range d.blocks[k] {
			fmt.Fprintf(&b, "  %s {\n    %s\n  }\n", k, body)
		}
	}
	if len(d.lifecycle) > 0 {
		b.WriteString("  lifecycle {\n")
		for _, k := range slices.Sorted(maps.Keys(d.lifecycle)) {
			fmt.Fprintf(&b, "    %s = %s\n", k, d.lifecycle[k])
		}
		b.WriteString("  }\n")
	}
	b.WriteString("}\n")
	return b.String()
}

func (d declaration) merge(o declaration) declaration {
	d.arguments, d.blocks, d.lifecycle = maps.Clone(d.arguments), maps.Clone(d.blocks), maps.Clone(d.lifecycle)
	maps.Copy(d.arguments, o.arguments)
	maps.Copy(d.blocks, o.blocks)
	maps.Copy(d.lifecycle, o.lifecycle)
	return d
}

func TestOverrideProperty(t *testing.T) {
	t.Parallel()
	pick := func(r *rand.Rand, options map[string][]string) map[string]string {
		out := map[string]string{}
		for _, k := range slices.Sorted(maps.Keys(options)) {
			if n := r.IntN(len(options[k]) + 1); n > 0 {
				out[k] = options[k][n-1]
			}
		}
		return out
	}
	kinds := []struct {
		header               string
		arguments, lifecycle map[string][]string
		block                string
		bodies               []string
	}{
		{header: `variable "v"`, arguments: map[string][]string{"type": {"string", "number", "list(string)"}, "default": {`"x"`, "5", "[]", "null"}, "sensitive": {"true", "false"}, "nullable": {"true", "false"}}, block: "validation", bodies: []string{"condition = var.v != null\n    error_message = \"x\"", "condition = var.v == 5\n    error_message = \"y\""}},
		{header: `output "o"`, arguments: map[string][]string{"value": {"var.v", "local.missing", "local.l"}, "sensitive": {"true", "false"}}},
		{header: `resource "terraform_data" "r"`, arguments: map[string][]string{"input": {"var.v", "local.l", "local.missing"}, "count": {"1", "2", `"x"`}, "inputt": {"1"}}, lifecycle: map[string][]string{"prevent_destroy": {"true", "var.v"}, "create_before_destroy": {"true"}, "ignore_changes": {"[input]", "[nope]"}}},
		{header: "locals", arguments: map[string][]string{"l": {"1", `"a"`, "local.missing", "local.l"}}},
	}
	changed, failing := 0, 0
	root := t.TempDir()
	for seed := range uint64(3000) {
		r := rand.New(rand.NewPCG(seed, 12))
		var base, first, second, merged strings.Builder
		for _, kind := range kinds {
			random := func() declaration {
				d := declaration{header: kind.header, arguments: pick(r, kind.arguments), lifecycle: pick(r, kind.lifecycle), blocks: map[string][]string{}}
				if kind.block != "" && r.IntN(3) == 0 {
					for range 1 + r.IntN(2) {
						d.blocks[kind.block] = append(d.blocks[kind.block], kind.bodies[r.IntN(len(kind.bodies))])
					}
				}
				return d
			}
			d := random()
			if kind.header == "locals" {
				d.arguments["l"] = "1" // An override needs a base value.
			}
			base.WriteString(d.String())
			for _, file := range []*strings.Builder{&first, &second} {
				if r.IntN(2) == 0 {
					o := random()
					file.WriteString(o.String())
					d = d.merge(o)
					changed++
				}
			}
			merged.WriteString(d.String())
		}
		findings := func(files map[string]string) []string {
			opt := Options{Trace: true, Root: root, Files: map[string][]byte{}}
			for name, text := range files {
				opt.Files[name] = []byte(text)
			}
			opt.Query = "[try(output.o, null), local.l, var.v]"
			var out []string
			r := check(t, opt)
			for _, d := range r.Diagnostics {
				out = append(out, d.Severity+" "+d.Code+" "+d.Address+" "+d.Message+" "+d.Expected+" "+d.Actual)
			}
			slices.Sort(out)
			return out
		}
		split := findings(map[string]string{"main.tf": base.String(), "a_override.tf": first.String(), "b_override.tf": second.String()})
		whole := findings(map[string]string{"main.tf": merged.String()})
		if !slices.Equal(split, whole) {
			t.Fatalf("seed %d\noverrides %q\nby hand   %q\nbase\n%s\na_override\n%s\nb_override\n%s", seed, split, whole, base.String(), first.String(), second.String())
		}
		if len(whole) > 0 {
			failing++
		}
	}
	if changed < 5000 || failing < 1000 {
		t.Fatalf("weak generator: %d overrides, %d modules with findings", changed, failing)
	}
}
