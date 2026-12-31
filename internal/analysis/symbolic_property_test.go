package analysis

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

func TestSymbolicCollectionBounds(t *testing.T) {
	rng := rand.New(rand.NewPCG(9, 31))
	s := &session{ctx: t.Context(), Options: snapshot(t, "").withShared(), seen: map[string]bool{}}
	m := s.newModule(nil, ".", "", nil)
	bounded := cty.UnknownVal(cty.List(cty.String)).Refine().NotNull().CollectionLengthLowerBound(1).CollectionLengthUpperBound(3).NewValue()
	symbolic := bindings{
		"on": cty.UnknownVal(cty.Bool).RefineNotNull(), "label": cty.UnknownVal(cty.String),
		"rows": bounded, "entry": cty.UnknownVal(cty.Object(map[string]cty.Type{"name": cty.String})),
	}
	for _, source := range []string{
		`rows`, `on ? [label, "one"] : []`, `on ? rows : null`,
		`[for row in rows : row]`, `[for row in rows : row if row != "one"]`,
		`{for row in rows : row => row...}`, `concat(rows, on ? [label] : [])`,
		`toset(concat(rows, [label]))`, `tolist(toset([label, "one"]))`,
		`[for row in toset([label, "one"]) : row]`, `toset([label, "one"])[*]`,
		`setunion([label], ["one"])[*]`,
		`entry[*].name`, `lookup({items = on ? rows : []}, "items", ["fallback"])`,
		`try(rows[1] == "one" ? [label] : [], rows)`, `coalesce(on ? rows : null, tolist([label]))`,
	} {
		t.Run(source, func(t *testing.T) {
			expr, ds := hclsyntax.ParseExpression([]byte(source), "main.tf", hcl.InitialPos)
			if ds.HasErrors() {
				t.Fatal(ds)
			}
			b := m.collectionBounds(expr, symbolic, m.eval(expr, symbolic))
			checked := 0
			for range 100 {
				words := []cty.Value{cty.StringVal("one"), cty.StringVal("two"), cty.NullVal(cty.String)}
				pick := func() cty.Value { return words[rng.IntN(len(words))] }
				entry := cty.ObjectVal(bindings{"name": pick()})
				if rng.IntN(2) == 0 {
					entry = cty.NullVal(entry.Type())
				}
				entries := make([]cty.Value, 1+rng.IntN(3))
				for i := range entries {
					entries[i] = pick()
				}
				values := bindings{"on": cty.BoolVal(rng.IntN(2) == 0), "label": pick(), "rows": cty.ListVal(entries), "entry": entry}
				v, ds := expr.Value(m.context(expr, values))
				if ds.HasErrors() || v.IsNull() {
					continue // Bounds only claim lengths for successful, non-null evaluations.
				}
				if !v.IsKnown() || v.LengthInt() < b.lower || v.LengthInt() > b.upper {
					t.Fatalf("concrete result %#v outside [%d, %d]", v, b.lower, b.upper)
				}
				checked++
			}
			if checked == 0 {
				t.Fatal("no successful concrete results")
			}
		})
	}
}

const propertyChild = `variable "label" {
  type = string
  nullable = false
}
output "label" { value = upper(var.label) }
output "independent" { value = "feedback" }
`

const propertyInputs = `variable "items" {
  type = map(object({ label = string, group = optional(string, "common") }))
  nullable = %[1]t
}
variable "rows" {
  type = list(string)
  nullable = false
}
variable "tags" {
  type = set(string)
  nullable = false
}
variable "entry" {
  type = object({ label = optional(string, "default") })
  nullable = true
}
variable "pair" {
  type = tuple([string, number, bool])
  nullable = false
}
variable "active" {
  type = bool
  nullable = false
}
variable "size" {
  type = number
  nullable = false
}
locals {
  alias = var.items
  selected = %[2]s
  labels = { for k, v in local.selected : k => v.label if v.label != "skip" }
  groups = { for k, v in local.selected : v.group => %[3]s... if %[4]s }
  settings = merge({ label = "fallback" }, var.entry == null ? {} : var.entry)
  z_first = upper(var.pair[0])
  z_second = var.pair[1] + var.size
  z_third = upper(var.pair[0])
  z_fourth = lower(var.pair[0])
  offset = %[5]d
}
`

type propertySample struct {
	name, vars string
	nonempty   bool
	nullInput  bool
}

type propertyModule struct {
	source, kind string
	samples      []propertySample
	strict       bool
}

func (m propertyModule) valid() bool {
	return m.kind == "clean" || m.kind == "dead filter" || m.kind == "module feedback"
}

// The non-empty samples exercise both arms, all dynamic levels and a grouped
// duplicate key. The empty sample skips all collection-driven instances.
func generatePropertyModule(r *rand.Rand) propertyModule {
	kinds := []string{"clean", "clean", "clean", "dead filter", "attribute typo", "dynamic typo", "provider typo", "child typo", "tuple typo", "count typo", "invalid count", "invalid each", "null set key", "nullable each", "module feedback"}
	kind := kinds[r.IntN(len(kinds))]
	nullable := kind == "nullable each" || r.IntN(2) == 0
	items := "local.alias"
	if nullable {
		items = "local.alias == null ? tomap({}) : local.alias"
	}
	groupValue, groupFilter := "v.label", "v.label != \"skip\""
	if kind == "dead filter" {
		groupValue, groupFilter = "v.lable", "false"
	}
	each := []string{"local.selected", `{ for k, v in local.selected : k => v if v.label != "skip" }`}[r.IntN(2)]
	if kind == "invalid each" {
		each = "try([var.rows[var.active ? 0 : 3]], local.selected)"
	}
	if kind == "nullable each" {
		each = "var.items"
	}
	label, part, arg, out := "each.value.label", "row.value", "cidr", "module.child.label"
	switch kind {
	case "attribute typo":
		label = "each.value.lable"
	case "dynamic typo":
		part = "row.valeu"
	case "provider typo":
		arg = "cidrr"
	case "child typo":
		out = "module.child.lable"
	case "tuple typo":
		out = "var.pair[3]"
	case "invalid each":
		label = "local.z_first"
	}
	count := []string{"length(var.rows)", "var.active ? 1 + local.offset : 0", "length(local.labels)"}[r.IntN(3)]
	countArg := "count.index"
	if kind == "count typo" {
		countArg = "count.indxe"
	}
	if kind == "invalid count" {
		count = "var.size"
	}
	tags := "toset([for tag in var.tags : upper(tag)])"
	if kind == "null set key" {
		tags = "var.tags"
	}

	childLabel := "var.active ? local.settings.label : var.pair[0]"
	if kind == "module feedback" {
		childLabel = "var.active ? module.child.independent : var.pair[0]"
	}
	module := propertyModule{kind: kind, strict: r.IntN(2) == 0}
	module.source = fmt.Sprintf(propertyInputs, nullable, items, groupValue, groupFilter, r.IntN(3)) + fmt.Sprintf(`
resource "fixture_rules" "item" {
  for_each = %s
  required { %s = %s }
  ingress { cidr = local.z_first }
  ingress { cidr = local.z_second }
  dynamic "ingress" {
    iterator = row
    for_each = var.rows
    content {
      cidr = %s
      dynamic "child" {
        for_each = [row.value]
        content {
          cidr = "${child.value}-${local.z_third}"
          other = local.z_fourth
        }
      }
    }
  }
}
resource "terraform_data" "counted" {
  count = %s
  input = %s
}
resource "terraform_data" "tagged" {
  for_each = %s
  input = each.key
}
module "child" {
  source = "./child"
  label = %s
}
output "result" { value = %s }
output "groups" { value = local.groups }
`, each, arg, label, part, count, countArg, tags, childLabel, out)
	word := fmt.Sprintf("item-%x", r.Uint32())
	key := fmt.Sprintf("key_%x", r.Uint32())
	nonempty := fmt.Sprintf(`{%s = { label = %q }, another = { label = "other", group = "common" }, filtered = { label = "skip" }}`, key, word)
	for _, sample := range []struct {
		name, items, rows, tags, entry string
		active                         bool
		size                           int
	}{
		{"nonempty-true", nonempty, fmt.Sprintf(`[%q, "second"]`, word), fmt.Sprintf(`[%q, "tag"]`, word), "{}", true, 1 + r.IntN(3)},
		{"nonempty-false", nonempty, `["another"]`, `["tag"]`, `{label = "given"}`, false, 1},
		{"empty", "{}", "[]", "[]", "null", false, 0},
	} {
		if kind == "invalid count" && sample.name == "nonempty-true" {
			sample.size = -1
		}
		if kind == "null set key" && sample.name == "nonempty-true" {
			sample.tags = `["tag", null]`
		}
		module.samples = append(module.samples, propertySample{
			name: sample.name, nonempty: sample.items != "{}",
			vars: fmt.Sprintf("items = %s\nrows = %s\ntags = %s\nentry = %s\npair = [%q, %d, %t]\nactive = %t\nsize = %d\n",
				sample.items, sample.rows, sample.tags, sample.entry, word, r.IntN(7), r.IntN(2) == 0, sample.active, sample.size),
		})
	}
	if nullable {
		vars := strings.Replace(module.samples[2].vars, "items = {}", "items = null", 1)
		module.samples = append(module.samples, propertySample{name: "nullable", vars: vars, nullInput: true})
	}
	return module
}

// Check the generator's witnesses independently of tfck input evaluation.
func checkPropertyInputs(m propertyModule) error {
	f, ds := hclsyntax.ParseConfig([]byte(m.source), "main.tf", hcl.InitialPos)
	if ds.HasErrors() {
		return fmt.Errorf("generator produced invalid HCL")
	}
	type constraint struct {
		typ      cty.Type
		nullable bool
	}
	contracts := make(map[string]constraint)
	for _, b := range f.Body.(*hclsyntax.Body).Blocks {
		if b.Type != "variable" {
			continue
		}
		a := b.Body.Attributes
		typ, _, ds := typeexpr.TypeConstraintWithDefaults(a["type"].Expr)
		if ds.HasErrors() {
			return fmt.Errorf("invalid generated type for %s", b.Labels[0])
		}
		nullable, _ := a["nullable"].Expr.Value(nil)
		contracts[b.Labels[0]] = constraint{typ, nullable.True()}
	}
	empty, nonempty := false, false
	for _, sample := range m.samples {
		empty = empty || sample.name == "empty"
		nonempty = nonempty || sample.nonempty
		f, ds := hclsyntax.ParseConfig([]byte(sample.vars), "sample.tfvars", hcl.InitialPos)
		if ds.HasErrors() {
			return fmt.Errorf("invalid generated input file %s", sample.name)
		}
		attrs, ds := f.Body.JustAttributes()
		if ds.HasErrors() || len(attrs) != len(contracts) {
			return fmt.Errorf("sample %s must supply exactly the declared variables", sample.name)
		}
		for name, c := range contracts {
			if attrs[name] == nil {
				return fmt.Errorf("sample %s omits %s", sample.name, name)
			}
			v, ds := attrs[name].Expr.Value(nil)
			if ds.HasErrors() || v.IsNull() && !c.nullable {
				return fmt.Errorf("sample %s has invalid value for %s", sample.name, name)
			}
			value, err := convert.Convert(v, c.typ)
			if err != nil {
				return fmt.Errorf("sample %s has wrong type for %s", sample.name, name)
			}
			if (sample.nonempty || sample.name == "empty") && (name == "items" || name == "rows" || name == "tags") &&
				(value.IsNull() || (value.LengthInt() > 0) != sample.nonempty) {
				return fmt.Errorf("sample %s has wrong collection size for %s", sample.name, name)
			}
		}
	}
	if !empty || !nonempty {
		return fmt.Errorf("generator requires empty and non-empty witnesses")
	}
	return nil
}

func propertyFinding(r Report, want Diagnostic, definite bool) bool {
	return slices.ContainsFunc(r.Diagnostics, func(d Diagnostic) bool {
		return d.Code == want.Code && d.Address == want.Address && d.Range == want.Range && d.Severity == "error" && (!definite || d.Certainty == "definite")
	})
}

func TestSymbolicProperties(t *testing.T) {
	opt := snapshot(t, "")
	opt.Provider = dynamicSchema(t)
	opt.Files["child/main.tf"] = []byte(propertyChild)
	const defaultIterations = 24
	iterations := defaultIterations
	if raw := os.Getenv("TFCK_PROPERTY_CASES"); raw != "" {
		var err error
		iterations, err = strconv.Atoi(raw)
		if err != nil || iterations < 1 {
			t.Fatal("TFCK_PROPERTY_CASES must be positive")
		}
	}
	for _, seed := range []uint64{1, 237, 8701, 65537} {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			opt := opt
			opt.Files = maps.Clone(opt.Files)
			t.Logf("PCG seed=(%d, 0), modules=%d", seed, iterations)
			rng := rand.New(rand.NewPCG(seed, 0))
			valid := 0
			for i := range iterations {
				m := generatePropertyModule(rng)
				if err := checkSymbolicProperties(t, opt, m); err != nil {
					t.Fatalf("seed=%d case=%d (%s): %v\n%s", seed, i, m.kind, err, m.source)
				}
				if m.valid() {
					valid++
				}
			}
			if iterations >= defaultIterations && (valid == 0 || valid == iterations) {
				t.Fatal("expected both clean and damaged modules")
			}
			t.Logf("all concrete inputs clean for %d valid modules; concrete errors witnessed for %d damaged modules", valid, iterations-valid)
		})
	}
}

func checkSymbolicProperties(t *testing.T, opt Options, m propertyModule) error {
	if err := checkPropertyInputs(m); err != nil {
		return err
	}
	opt.Files["main.tf"] = []byte(m.source)
	profiles := []bool{m.strict}
	if m.kind == "nullable each" || m.kind == "null set key" {
		profiles = []bool{false, true}
	}
	for _, strict := range profiles {
		opt.Strict = strict
		symbolic := check(t, opt)
		if !reflect.DeepEqual(symbolic, check(t, opt)) {
			return fmt.Errorf("repeated symbolic reports differ (strict=%t)", strict)
		}
		warm := opt
		warm.Cache = new(SyntaxCache)
		check(t, warm)
		if !reflect.DeepEqual(symbolic, check(t, warm)) {
			return fmt.Errorf("warm symbolic report differs (strict=%t)", strict)
		}

		concrete := make([]Report, len(m.samples))
		partial := make([]Report, len(m.samples))
		allClean := true
		for i, sample := range m.samples {
			input := opt
			input.Concrete = true
			input.Vars = []string{"sample.tfvars"}
			input.Files[input.Vars[0]] = []byte(sample.vars)
			if sample.name == "nonempty-false" {
				groups := `length([for group in local.groups : group if length(group) > 1]) > 0`
				if m.kind == "dead filter" {
					groups = "length(local.groups) == 0"
				}
				// These bodies have no virtual trace nodes. The query returns true
				// on a real witness and null otherwise; Answer exposes nullability.
				input.Query = fmt.Sprintf(`(length(local.labels) > 0 && %s && length([
  for item in fixture_rules.item : item if length([for rule in item.ingress : rule if length(rule.child) > 0]) > 0
]) > 0) ? true : null`, groups)
			}
			r := check(t, input)
			if input.Query != "" && (r.Answer == nil || !r.Answer.Known || r.Answer.Nullability != "non_null") {
				return fmt.Errorf("sample %s has no concrete comprehension or nested block witness", sample.name)
			}
			input.Cache = warm.Cache
			if !reflect.DeepEqual(r, check(t, input)) {
				return fmt.Errorf("warm concrete report differs for %s (strict=%t)", sample.name, strict)
			}
			concrete[i] = r
			// Supplying a subset of the same assignments must not invalidate a
			// definite error; omitted inputs still follow symbolic semantics.
			refined := opt
			refined.Vars = input.Vars
			lines := strings.Split(strings.TrimSuffix(sample.vars, "\n"), "\n")
			refined.Files[refined.Vars[0]] = []byte(strings.Join(lines[:1+(i+len(m.kind))%(len(lines)-1)], "\n"))
			partial[i] = check(t, refined)
			if m.valid() && r.Errors != 0 {
				return fmt.Errorf("valid sample %s failed: %v", sample.name, r.Diagnostics)
			}
			allClean = allClean && r.Errors == 0
			var nullAddress, nullCode string
			switch {
			case sample.nullInput && m.kind == "nullable each":
				nullAddress, nullCode = "fixture_rules.item", "TFCK_EACH"
			case sample.name == "nonempty-true" && m.kind == "null set key":
				nullAddress, nullCode = "terraform_data.tagged", "TFCK_KEY"
			}
			nullExpansion := func(d Diagnostic) bool {
				return d.Address == nullAddress && d.Code == nullCode && d.Severity == "error"
			}
			if nullAddress != "" {
				if !slices.ContainsFunc(r.Diagnostics, nullExpansion) {
					return fmt.Errorf("explicit null must fail concrete expansion with %s (strict=%t)", nullCode, strict)
				}
				warned := slices.ContainsFunc(symbolic.Diagnostics, func(d Diagnostic) bool {
					return d.Address == nullAddress && d.Code == "TFCK_NULL_META" && d.Severity == "warning" && d.Certainty == "possible"
				})
				if warned != strict {
					return fmt.Errorf("nullable expansion warning present=%t in strict=%t", warned, strict)
				}
			}
			for _, d := range r.Diagnostics {
				if d.Code == "TFCK_TYPE" || d.Code == "TFCK_REQUIRED" || d.Code == "TFCK_NULL" {
					return fmt.Errorf("sample %s violates its input contract: %s at %v", sample.name, d.Code, d.Range)
				}
				if d.Severity != "error" || d.Code != "TFCK_COUNT" && d.Code != "TFCK_EACH" && d.Code != "TFCK_KEY" {
					continue
				}
				if nullExpansion(d) {
					continue
				}
				signaled := slices.ContainsFunc(symbolic.Diagnostics, func(s Diagnostic) bool {
					return s.Address == d.Address && (s.Code == "TFCK_COUNT" || s.Code == "TFCK_KEYS" || s.Code == "TFCK_APPLY_KEYS")
				})
				if !signaled {
					return fmt.Errorf("silent expansion failed for %s: %s at %v", sample.name, d.Code, d.Range)
				}
			}
		}
		// Traced representatives must be real in at least one non-empty run.
		for _, node := range symbolic.Nodes {
			if !node.Virtual {
				continue
			}
			witness := false
			for i, r := range concrete {
				witness = witness || m.samples[i].nonempty && slices.ContainsFunc(r.Nodes, func(n Node) bool {
					return !n.Virtual && n.Kind == node.Kind && n.Address == node.Address && n.Range == node.Range
				})
			}
			if !witness {
				return fmt.Errorf("virtual %s at %v has no real non-empty instance", node.Address, node.Range)
			}
		}
		if allClean && symbolic.Errors != 0 {
			return fmt.Errorf("all concrete samples are clean but symbolic analysis reports %d errors", symbolic.Errors)
		}
		for _, d := range symbolic.Diagnostics {
			if d.Severity != "error" {
				continue
			}
			switch d.Certainty {
			case "definite":
				for i, r := range concrete {
					if !propertyFinding(partial[i], d, true) {
						return fmt.Errorf("learning part of %s removed definite %s at %v", m.samples[i].name, d.Code, d.Range)
					}
					if !propertyFinding(r, d, true) {
						return fmt.Errorf("definite %s at %v is absent from sample %s (findings: %v)", d.Code, d.Range, m.samples[i].name, r.Diagnostics)
					}
				}
			case "possible":
				witness := false
				for i, r := range concrete {
					witness = witness || m.samples[i].nonempty && propertyFinding(r, d, false)
				}
				if !witness {
					return fmt.Errorf("possible %s at %v has no non-empty witness", d.Code, d.Range)
				}
			default:
				return fmt.Errorf("error %s at %v has unexpected certainty %q", d.Code, d.Range, d.Certainty)
			}
		}
		if allClean && !m.valid() {
			return fmt.Errorf("mutation %q had no concrete witness", m.kind)
		}
	}
	return nil
}
