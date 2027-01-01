package crosscheck

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// A crashCase is one input: the files of a revision and of its base revision,
// by slash-separated path. Only limits a run to one entry point while shrinking.
type crashCase struct {
	Seed  uint64
	Only  string
	Files map[string]string
	Base  map[string]string
}

func crashConfig(name string) bool {
	return strings.HasSuffix(name, ".tf") || strings.HasSuffix(name, ".tf.json")
}

// crashCorpus reads the configurations of the repository, one per directory.
func crashCorpus() []map[string]string {
	var out []map[string]string
	for _, root := range []string{"../../examples", "../pattern/testdata", "../../cmd/tfck/testdata", "../analysis/testdata", "../provider/testdata"} {
		dirs := map[string]map[string]string{}
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			b, err := os.ReadFile(p)
			if err != nil || len(b) > 20_000 {
				return nil
			}
			name := d.Name()
			switch {
			case strings.HasSuffix(name, "schema.json"):
				name = "schema.json"
			case strings.HasSuffix(name, "catalog.json"):
				name = "catalog.json"
			case !crashConfig(name) && !strings.HasSuffix(name, ".tfvars") && !strings.HasSuffix(name, ".tftest.hcl") && name != ".terraform.lock.hcl":
				return nil
			}
			dir := filepath.Dir(p)
			if dirs[dir] == nil {
				dirs[dir] = map[string]string{}
			}
			dirs[dir][name] = string(b)
			return nil
		})
		for _, dir := range slices.Sorted(maps.Keys(dirs)) {
			out = append(out, dirs[dir])
		}
	}
	return out
}

type crashGen struct{ *rand.Rand }

func (g crashGen) pick(s ...string) string { return s[g.IntN(len(s))] }
func (g crashGen) maybe(p int) bool        { return g.IntN(100) < p }

// module writes a configuration whose references are all declared.
func (g crashGen) module(child bool) (files map[string]string, required []string) {
	var decl, res, out strings.Builder
	strs, colls, nums := []string{`"x"`}, []string{`["a", "b"]`, `{ k = "v" }`}, []string{"2"}
	for i := range 1 + g.IntN(3) {
		name := fmt.Sprintf("v%d", i)
		typ, def := "string", `"d"`
		switch g.IntN(6) {
		case 0:
			typ, def = "number", "3"
			nums = append(nums, "var."+name)
		case 1:
			typ, def = "list(string)", `["a"]`
			colls = append(colls, "toset(var."+name+")")
		case 2:
			typ, def = "map(object({ a = string, b = optional(number, 1) }))", `{ k = { a = "v" } }`
			colls = append(colls, "var."+name)
		case 3:
			typ, def = "bool", "true"
		default:
			strs = append(strs, "var."+name)
		}
		fmt.Fprintf(&decl, "variable %q {\n  type = %s\n", name, typ)
		if g.maybe(70) {
			fmt.Fprintf(&decl, "  default = %s\n", def)
		} else {
			required = append(required, fmt.Sprintf("%s = %s\n", name, def))
		}
		if g.maybe(20) {
			fmt.Fprintf(&decl, "  sensitive = %v\n", g.maybe(50))
		}
		if g.maybe(20) {
			fmt.Fprintf(&decl, "  nullable = %v\n", g.maybe(50))
		}
		if g.maybe(25) {
			fmt.Fprintf(&decl, "  validation {\n    condition     = var.%s != null\n    error_message = \"bad ${var.%s == null}\"\n  }\n", name, name)
		}
		decl.WriteString("}\n")
	}
	if g.maybe(80) {
		decl.WriteString("locals {\n")
		for i := range 1 + g.IntN(3) {
			name := fmt.Sprintf("l%d", i)
			value := g.pick(
				"\"p-${"+g.pick(strs...)+"}\"",
				"length("+g.pick(colls...)+") > "+g.pick(nums...)+" ? "+g.pick(strs...)+" : null",
				"[for k, v in "+g.pick(colls...)+" : k]",
				"try("+g.pick(strs...)+", null)",
				"<<-EOT\n    %{for x in "+g.pick(colls...)+"}é😀 ${x}%{endfor}\n  EOT",
				"merge({ a = 1 }, { \"b.c\" = "+g.pick(nums...)+" })",
			)
			fmt.Fprintf(&decl, "  %s = %s\n", name, value)
			if strings.HasPrefix(value, "\"p-") {
				strs = append(strs, "local."+name)
			}
		}
		decl.WriteString("}\n")
	}
	provider := g.maybe(70)
	if provider {
		decl.WriteString("terraform {\n  required_providers {\n    ex = { source = \"hashicorp/ex\", version = \">= 1.0\" }\n  }\n")
		if !child && g.maybe(30) {
			decl.WriteString("  backend \"s3\" {\n    bucket = \"b\"\n    key    = \"k\"\n  }\n")
		}
		decl.WriteString("}\n")
		if !child {
			decl.WriteString("provider \"ex\" {\n  region = \"r\"\n}\nprovider \"ex\" {\n  alias = \"east\"\n}\n")
		}
	}
	var refs, addresses []string
	for i := range 1 + g.IntN(4) {
		name := fmt.Sprintf("r%d", i)
		kind := g.pick("terraform_data", "terraform_data", "ex_thing", "ex_db")
		block := g.pick("resource", "resource", "resource", "data", "ephemeral")
		if block != "resource" {
			kind = "ex_db"
		}
		address := kind + "." + name
		if block != "resource" {
			address = block + "." + address
		}
		fmt.Fprintf(&res, "# The %s.\n%s %q %q {\n", name, block, kind, name)
		inst, key := "", ""
		switch g.IntN(4) {
		case 0:
			fmt.Fprintf(&res, "  count = %s\n", g.pick(nums...))
			inst, key = "[0]", "count.index"
		case 1:
			fmt.Fprintf(&res, "  for_each = %s\n", g.pick(colls...))
			inst, key = "[\"k\"]", "each.key"
		}
		value := g.pick(strs...)
		if key != "" && g.maybe(40) {
			value = "\"n-${" + key + "}\""
		}
		switch kind {
		case "terraform_data":
			fmt.Fprintf(&res, "  input = %s\n", value)
			if g.maybe(25) {
				fmt.Fprintf(&res, "  provisioner \"local-exec\" {\n    command = \"echo ${self.id}\"\n  }\n")
			}
		case "ex_db":
			fmt.Fprintf(&res, "  name = %s\n", value)
		case "ex_thing":
			fmt.Fprintf(&res, "  name = %s\n  dynamic \"rule\" {\n    for_each = %s\n    content {\n      port = %s\n    }\n  }\n", value, g.pick(colls...), g.pick(nums...))
			if g.maybe(50) {
				fmt.Fprintf(&res, "  config = { a = %s }\n", value)
			}
		}
		if provider && kind != "terraform_data" && !child && g.maybe(30) {
			res.WriteString("  provider = ex.east\n")
		}
		if len(refs) > 0 && g.maybe(30) {
			fmt.Fprintf(&res, "  depends_on = [%s]\n", g.pick(addresses...))
		}
		if block == "resource" && g.maybe(25) {
			fmt.Fprintf(&res, "  lifecycle {\n    create_before_destroy = true\n    precondition {\n      condition     = %s != \"\"\n      error_message = \"e\"\n    }\n  }\n", g.pick(strs...))
		}
		res.WriteString("}\n")
		if block != "ephemeral" {
			refs = append(refs, address+inst+".id")
		}
		addresses = append(addresses, address)
		if block == "resource" && g.maybe(20) {
			fmt.Fprintf(&res, "moved {\n  from = %s.old_%s\n  to   = %s\n}\n", kind, name, address)
		}
		if block == "resource" && inst == "" && g.maybe(15) {
			fmt.Fprintf(&res, "import {\n  to = %s\n  id = %s\n}\n", address, g.pick(strs...))
		}
	}
	files = map[string]string{}
	if !child && g.maybe(50) {
		sub, need := g.module(true)
		name := g.pick("child", "modules/child")
		for f, text := range sub {
			files[name+"/"+f] = text
		}
		fmt.Fprintf(&res, "module \"m\" {\n  source = \"./%s\"\n", name)
		for _, line := range need {
			res.WriteString("  " + line)
		}
		if g.maybe(30) {
			res.WriteString("  count = 1\n")
			refs = append(refs, "module.m[0].o0")
		} else {
			refs = append(refs, "module.m.o0")
		}
		res.WriteString("}\n")
	}
	if !child && g.maybe(25) {
		fmt.Fprintf(&res, "check \"c\" {\n  data \"ex_db\" \"probe\" {\n    name = %s\n  }\n  assert {\n    condition     = data.ex_db.probe.id != \"\"\n    error_message = \"e\"\n  }\n}\n", g.pick(strs...))
	}
	if !child && g.maybe(20) {
		res.WriteString("removed {\n  from = ex_thing.gone\n  lifecycle {\n    destroy = false\n  }\n}\n")
	}
	if !child && g.maybe(15) {
		fmt.Fprintf(&res, "action \"ex_run\" \"go\" {\n  config {\n    arg = %s\n  }\n}\n", g.pick(nums...))
	}
	if !child && g.maybe(15) {
		res.WriteString("data \"terraform_remote_state\" \"net\" {\n  backend = \"s3\"\n  config = { bucket = \"b\", key = \"k\" }\n}\noutput \"remote\" {\n  value = data.terraform_remote_state.net.outputs.o0\n}\n")
	}
	refs = append(refs, strs...)
	fmt.Fprintf(&out, "output \"o0\" {\n  value = %s\n}\n", g.pick(refs...))
	for i := range g.IntN(3) {
		fmt.Fprintf(&out, "output \"o%d\" {\n  value = [%s, %s]\n}\n", i+1, g.pick(refs...), g.pick(refs...))
	}
	if g.maybe(50) {
		files["main.tf"] = decl.String() + res.String() + out.String()
	} else {
		files["variables.tf"], files["main.tf"], files["outputs.tf"] = decl.String(), res.String(), out.String()
	}
	return files, required
}

const crashSchema = `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/ex":{
"provider":{"block":{"attributes":{"region":{"type":"string","optional":true}}}},
"resource_schemas":{"ex_thing":{"version":0,"block":{"attributes":{"id":{"type":"string","computed":true},"name":{"type":"string","required":true},
"config":{"type":["object",{"a":"string","b":["list",["object",{"c":"number","d":"bool"},["d"]]]},["b"]],"optional":true},
"nested":{"nested_type":{"nesting_mode":"set","attributes":{"x":{"type":["map","string"],"optional":true}}},"optional":true},
"secret":{"type":"string","optional":true,"sensitive":true,"write_only":true}},
"block_types":{"rule":{"nesting_mode":"list","max_items":3,"block":{"attributes":{"port":{"type":"number","optional":true}}}},"one":{"nesting_mode":"single","block":{}}}}},
"ex_db":{"version":0,"block":{"attributes":{"id":{"type":"string","computed":true},"name":{"type":"string","optional":true}}}}},
"resource_identity_schemas":{"ex_db":{"version":0,"attributes":{"name":{"type":"string","required_for_import":true},"zone":{"type":"string","optional_for_import":true}}}},
"data_source_schemas":{"ex_db":{"version":0,"block":{"attributes":{"id":{"type":"string","computed":true},"name":{"type":"string","optional":true}}}}},
"ephemeral_resource_schemas":{"ex_db":{"version":0,"block":{"attributes":{"id":{"type":"string","computed":true},"name":{"type":"string","optional":true}}}}},
"action_schemas":{"ex_run":{"block":{"attributes":{"arg":{"type":"number","required":true}}}}},
"functions":{"join":{"return_type":"string","parameters":[{"name":"a","type":"string"}],"variadic_parameter":{"name":"b","type":"string"}}}}}}`

const crashCatalog = `{"version":1,"resources":{"ex_thing":{"name":[{"kind":"regex","pattern":"^[a-z-]+$"},{"kind":"enum","values":["a","x"]},{"kind":"conflicts_with","fields":["config"]}],"config":[{"kind":"required_with","fields":["name"]}]},"ex_db":{"name":[{"kind":"integer_range","min":0,"max":9}]}}}`

const crashLock = "provider \"registry.terraform.io/hashicorp/ex\" {\n  version     = \"1.2.3\"\n  constraints = \">= 1.0\"\n  hashes      = [\"h1:abc=\", \"zh:def\"]\n}\n"

// generate writes a valid root module with the files that can belong to it.
func (g crashGen) generate() map[string]string {
	files, required := g.module(false)
	if g.maybe(20) { // An override file that declares one of the blocks again.
		var blocks []string
		for _, name := range slices.Sorted(maps.Keys(files)) {
			for _, r := range crashRanges(files[name]) {
				text := files[name][r.start:r.end]
				if r.kind == "block" && !strings.Contains(name, "/") && slices.ContainsFunc([]string{"resource ", "data ", "variable ", "output ", "module "}, func(p string) bool { return strings.HasPrefix(text, p) }) {
					blocks = append(blocks, text+"\n")
				}
			}
		}
		files["z_override.tf"] = g.pick(blocks...)
	}
	files["schema.json"] = crashSchema
	if g.maybe(40) {
		files["catalog.json"] = crashCatalog
	}
	if g.maybe(40) {
		files[".terraform.lock.hcl"] = crashLock
	}
	if len(required) > 0 || g.maybe(30) {
		files[g.pick("terraform.tfvars", "a.auto.tfvars", "env/prod.tfvars")] = strings.Join(required, "")
	}
	if g.maybe(20) {
		files["main.tftest.hcl"] = "variables {\n  v0 = \"t\"\n}\nmock_provider \"ex\" {}\nrun \"one\" {\n  command = plan\n  assert {\n    condition     = output.o0 != null\n    error_message = \"e\"\n  }\n  expect_failures = [var.v0]\n}\n"
	}
	if g.maybe(10) {
		files[".tfck.hcl"] = "rules {\n  TFCK_UNUSED = \"off\"\n  TFCK_UNTYPED = \"error\"\n}\n"
	}
	return files
}

// crashJSON writes native configuration in the JSON syntax.
func crashJSON(src string) (string, bool) {
	f, ds := hclsyntax.ParseConfig([]byte(src), "x.tf", hcl.InitialPos)
	if ds.HasErrors() {
		return "", false
	}
	var body func(b *hclsyntax.Body) map[string]any
	var value func(e hclsyntax.Expression) any
	value = func(e hclsyntax.Expression) any {
		text := string(e.Range().SliceBytes([]byte(src)))
		switch x := e.(type) {
		case *hclsyntax.ObjectConsExpr:
			out := map[string]any{}
			for _, item := range x.Items {
				k, ds := item.KeyExpr.Value(nil)
				if ds.HasErrors() || k.Type() != cty.String || !k.IsKnown() || k.IsNull() {
					return "${" + text + "}"
				}
				out[k.AsString()] = value(item.ValueExpr)
			}
			return out
		case *hclsyntax.TupleConsExpr:
			out := []any{}
			for _, item := range x.Exprs {
				out = append(out, value(item))
			}
			return out
		case *hclsyntax.TemplateExpr:
			if len(text) > 1 && text[0] == '"' {
				return text[1 : len(text)-1]
			}
		}
		if json.Valid([]byte(text)) {
			return json.RawMessage(text)
		}
		return "${" + text + "}"
	}
	body = func(b *hclsyntax.Body) map[string]any {
		out := map[string]any{}
		for name, a := range b.Attributes {
			text := string(a.Expr.Range().SliceBytes([]byte(src)))
			switch name {
			case "type", "from", "to", "provider":
				out[name] = text
			case "depends_on", "ignore_changes", "replace_triggered_by":
				out[name] = strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune("[], \n", r) })
			default:
				out[name] = value(a.Expr)
			}
		}
		for _, block := range b.Blocks {
			keys := append([]string{block.Type}, block.Labels...)
			at := out
			for _, key := range keys[:len(keys)-1] {
				next, ok := at[key].(map[string]any)
				if !ok {
					next = map[string]any{}
					at[key] = next
				}
				at = next
			}
			last := keys[len(keys)-1]
			list, _ := at[last].([]any)
			at[last] = append(list, body(block.Body))
		}
		return out
	}
	b, err := json.MarshalIndent(body(f.Body.(*hclsyntax.Body)), "", " ")
	return string(b) + "\n", err == nil
}

// Larger exponents than 1e99999 take Terraform and its language library seconds
// to write out as text.
var crashJunk = []string{"null", "var.nope", "1e99999", "123456789012345678901234567890", "-1", "\"\"", "\"\xff\xfe\"", "{}", "[]", "true", "unknown", "self", "each.value", "count.index",
	"timestamp()", "file(\"/dev/null\")", "module.m", "terraform_data.r0", "var", "local", "sensitive(1)", "[for x in var.nope : x...]", "{ (null) = 1 }", "\"${", "<<E\nx",
	"range(1000000000)", "toset([null])", "one([1, 2])", "*", "?", ".", "[*]", "...", "}", "{", "\"", "é", "\r", "#", "/*", "=", ",", "nonsensitive(var.v0)", "provider::ex::join()", "\x00"}

func (g crashGen) junk() string {
	switch g.IntN(12) {
	case 0:
		n := 1 + g.IntN(300)
		return strings.Repeat("[", n) + "1" + strings.Repeat("]", n)
	case 1:
		return strings.Repeat("!", 1+g.IntN(2000)) + "true"
	case 2:
		return "\"" + strings.Repeat("a", 20_000) + "\""
	}
	return crashJunk[g.IntN(len(crashJunk))]
}

type crashRange struct {
	start, end int
	kind       string // block, attribute, value, label, body or name
}

func crashRanges(src string) (out []crashRange) {
	f, _ := hclsyntax.ParseConfig([]byte(src), "x.tf", hcl.InitialPos)
	if f == nil {
		return nil
	}
	add := func(r hcl.Range, kind string) {
		if r.Start.Byte >= 0 && r.Start.Byte <= r.End.Byte && r.End.Byte <= len(src) {
			out = append(out, crashRange{r.Start.Byte, r.End.Byte, kind})
		}
	}
	var walk func(b *hclsyntax.Body)
	walk = func(b *hclsyntax.Body) {
		for _, name := range slices.Sorted(maps.Keys(b.Attributes)) {
			a := b.Attributes[name]
			add(a.SrcRange, "attribute")
			add(a.Expr.Range(), "value")
			add(a.NameRange, "name")
		}
		for _, block := range b.Blocks {
			add(block.Range(), "block")
			add(block.TypeRange, "name")
			for _, r := range block.LabelRanges {
				add(r, "label")
			}
			if i, j := block.OpenBraceRange.End.Byte, block.CloseBraceRange.Start.Byte; i <= j && j <= len(src) {
				out = append(out, crashRange{i, j, "body"})
			}
			walk(block.Body)
		}
	}
	walk(f.Body.(*hclsyntax.Body))
	return out
}

// mutateHCL changes one part of a native file.
func (g crashGen) mutateHCL(src string) string {
	splice := func(r crashRange, text string) string { return src[:r.start] + text + src[r.end:] }
	ranges := crashRanges(src)
	if len(ranges) > 0 && g.maybe(65) {
		r := ranges[g.IntN(len(ranges))]
		o := ranges[g.IntN(len(ranges))]
		part := src[r.start:r.end]
		switch r.kind {
		case "block", "attribute":
			switch g.IntN(4) {
			case 0:
				return splice(r, "")
			case 1:
				return splice(r, part+"\n"+part)
			case 2:
				return splice(r, part+"\n"+src[o.start:o.end])
			}
			return splice(r, src[o.start:o.end])
		case "label":
			return splice(r, g.pick("", part+" "+part, "\"\"", "\"a.b\"", "\"é\"", strings.Trim(part, "\""), src[o.start:o.end], "\"r0\"", "\"terraform_data\""))
		case "body":
			return splice(r, g.pick("", "\n", src[o.start:o.end]))
		case "name":
			return splice(r, g.pick("", src[o.start:o.end], "for_each", "count", "provider", "depends_on", "dynamic", "lifecycle", "content", "locals", "module", "variable", "source", "version", "_", "each", "moved", "import", "check", "removed", "resource"))
		}
		return splice(r, g.pick(g.junk(), g.junk(), src[o.start:o.end], "["+part+"]", "{ a = "+part+" }", part+"."+g.junk(), part+"["+g.junk()+"]", "\"${"+part+"}\""))
	}
	tokens, _ := hclsyntax.LexConfig([]byte(src), "x.tf", hcl.InitialPos)
	if len(tokens) < 2 {
		return src + g.junk()
	}
	t := tokens[g.IntN(len(tokens))].Range
	u := tokens[g.IntN(len(tokens))].Range
	r := crashRange{start: min(t.Start.Byte, len(src)), end: min(t.End.Byte, len(src))}
	other := src[min(u.Start.Byte, len(src)):min(u.End.Byte, len(src))]
	switch g.IntN(6) {
	case 0:
		return splice(r, "")
	case 1:
		return splice(r, src[r.start:r.end]+src[r.start:r.end])
	case 2:
		return splice(r, other)
	case 3:
		return src[:g.IntN(len(src)+1)]
	case 4:
		at := g.IntN(len(src) + 1)
		return src[:at] + g.junk() + src[at:]
	}
	return splice(r, g.junk())
}

// crashNodes lists every place of a JSON document with a change to it.
func crashNodes(v any, set func(any), out *[]func(crashGen)) {
	*out = append(*out, func(g crashGen) {
		switch x := v.(type) {
		case map[string]any:
			keys := slices.Sorted(maps.Keys(x))
			if len(keys) > 0 && g.maybe(70) {
				k := keys[g.IntN(len(keys))]
				switch g.IntN(3) {
				case 0:
					delete(x, k)
				case 1:
					x[k+g.pick("", "_2", " ", ".x")] = x[keys[g.IntN(len(keys))]]
					if g.maybe(50) {
						delete(x, k)
					}
				default:
					x[g.pick("type", "optional", "computed", "required", "block", "nested_type", "version", "count", "for_each", "//", "source", "default", "")] = x[k]
				}
				set(x)
				return
			}
		case []any:
			if len(x) > 0 && g.maybe(70) {
				i := g.IntN(len(x))
				switch g.IntN(3) {
				case 0:
					set(slices.Delete(slices.Clone(x), i, i+1))
				case 1:
					set(append(slices.Clone(x), x[i]))
				default:
					set(append(slices.Clone(x), g.pick("z", "a", "c", "string")))
				}
				return
			}
		case string:
			if g.maybe(40) {
				set(g.pick("z", x+x, "", "string", "number", "list", "set", "map", "object", "tuple", "dynamic", "single", "group", "${"+x+"}", "${var.nope}", "hashicorp/ex", "./child", "../", ".", "\u0000"))
				return
			}
		}
		deep := any("string")
		for range 1 + g.IntN(200) {
			deep = []any{g.pick("list", "map", "set"), deep}
		}
		set([]any{nil, 1e308, -1, true, "x", map[string]any{}, []any{}, []any{v}, []any{v, v}, map[string]any{"a": v}, deep, json.Number("1e99999")}[g.IntN(12)])
	})
	switch x := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(x)) {
			crashNodes(x[k], func(n any) { x[k] = n }, out)
		}
	case []any:
		for i := range x {
			crashNodes(x[i], func(n any) { x[i] = n }, out)
		}
	}
}

func (g crashGen) mutateJSON(src string) string {
	var doc any
	if g.maybe(15) || json.Unmarshal([]byte(src), &doc) != nil {
		at := g.IntN(len(src) + 1)
		return src[:at] + g.pick("", g.junk(), "}", "\"", ",") + src[min(len(src), at+g.IntN(20)):]
	}
	var places []func(crashGen)
	crashNodes(doc, func(n any) { doc = n }, &places)
	places[g.IntN(len(places))](g)
	b, err := json.Marshal(doc)
	if err != nil {
		return src
	}
	return string(b)
}

// mutate breaks one thing in a set of files.
func (g crashGen) mutate(files map[string]string) {
	names := slices.Sorted(maps.Keys(files))
	if len(names) == 0 {
		return
	}
	// Configuration is most of what can go wrong.
	name := names[g.IntN(len(names))]
	for range 2 {
		if !crashConfig(name) && name != "schema.json" {
			name = names[g.IntN(len(names))]
		}
	}
	src := files[name]
	switch g.IntN(20) {
	case 0:
		delete(files, name)
	case 1:
		files[path.Join(path.Dir(name), g.pick("override.tf", "a_override.tf", "copy.tf", "x.tfvars", "y.tftest.hcl"))] = src
	case 2:
		if j, ok := crashJSON(src); ok && strings.HasSuffix(name, ".tf") {
			delete(files, name)
			files[name+".json"] = j
		}
	case 3:
		files[name] = g.pick("", "\n", "\ufeff"+src, strings.ReplaceAll(src, "\n", "\r\n"), src+src, strings.TrimRight(src, "\n}"), g.junk())
	case 4:
		for _, n := range names {
			if path.Dir(n) == path.Dir(name) && crashConfig(n) {
				delete(files, n)
			}
		}
	default:
		if strings.HasSuffix(name, ".json") {
			files[name] = g.mutateJSON(src)
		} else {
			files[name] = g.mutateHCL(src)
		}
	}
}

// crashInput makes the input of a seed: mostly a broken configuration, sometimes
// an intact one, on which edits can be checked.
func crashInput(seed uint64, corpus []map[string]string) crashCase {
	g := crashGen{rand.New(rand.NewPCG(seed, 1))}
	var files map[string]string
	if len(corpus) > 0 && g.maybe(20) {
		files = maps.Clone(corpus[g.IntN(len(corpus))])
		if _, ok := files["schema.json"]; !ok && g.maybe(50) {
			files["schema.json"] = crashSchema
		}
	} else {
		files = g.generate()
	}
	if g.maybe(20) { // The same module in the JSON syntax.
		for _, name := range slices.Sorted(maps.Keys(files)) {
			if j, ok := crashJSON(files[name]); ok && strings.HasSuffix(name, ".tf") && g.maybe(80) {
				delete(files, name)
				files[name+".json"] = j
			}
		}
	}
	c := crashCase{Seed: seed, Files: files, Base: maps.Clone(files)}
	if g.maybe(35) {
		return c
	}
	for range 1 + g.IntN(4)*g.IntN(2) {
		g.mutate(c.Files)
	}
	switch g.IntN(12) {
	case 0:
		c.Base = map[string]string{}
	case 1:
		c.Files = map[string]string{}
	case 2, 3, 4:
		g.mutate(c.Base)
	}
	return c
}

// crashShrink removes files, then blocks, arguments, lines, words and JSON
// members, while the failure stays. fails must not change its argument.
func crashShrink(c crashCase, budget int, fails func(crashCase) bool) crashCase {
	deadline := time.Now().Add(time.Minute)
	for _, base := range []bool{false, true} {
		side := func(d *crashCase) *map[string]string {
			if base {
				return &d.Base
			}
			return &d.Files
		}
		edit := func(change func(m map[string]string)) bool {
			if budget <= 0 || time.Now().After(deadline) {
				return false
			}
			d := c
			m := maps.Clone(*side(&d))
			change(m)
			if maps.Equal(m, *side(&c)) {
				return false
			}
			budget--
			*side(&d) = m
			if !fails(d) {
				return false
			}
			c = d
			return true
		}
		edit(func(m map[string]string) { clear(m) })
		for _, name := range slices.Sorted(maps.Keys(*side(&c))) {
			if edit(func(m map[string]string) { delete(m, name) }) {
				continue
			}
			for again := true; again; {
				again = false
				src := (*side(&c))[name]
				for _, r := range crashRanges(src) {
					if (r.kind == "block" || r.kind == "attribute") && edit(func(m map[string]string) { m[name] = src[:r.start] + src[r.end:] }) {
						again = true
						break
					}
				}
			}
			for again := strings.HasSuffix(name, ".json"); again; {
				again = false
				var doc any
				if json.Unmarshal([]byte((*side(&c))[name]), &doc) != nil {
					break
				}
				for _, small := range crashSmaller(doc) {
					b, _ := json.MarshalIndent(small, "", " ")
					if edit(func(m map[string]string) { m[name] = string(b) + "\n" }) {
						again = true
						break
					}
				}
			}
			for _, sep := range []string{"\n", " "} {
				for size := len(strings.SplitAfter((*side(&c))[name], sep)) / 2; size > 0; size /= 2 {
					for at := 0; budget > 0 && time.Now().Before(deadline); {
						parts := strings.SplitAfter((*side(&c))[name], sep)
						if at+size > len(parts) {
							break
						}
						if !edit(func(m map[string]string) { m[name] = strings.Join(slices.Delete(parts, at, at+size), "") }) {
							at += size
						}
					}
				}
			}
		}
	}
	return c
}

// crashSmaller lists a document with one member less.
func crashSmaller(v any) (out []any) {
	switch x := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(x)) {
			y := maps.Clone(x)
			delete(y, k)
			out = append(out, y)
			for _, small := range crashSmaller(x[k]) {
				z := maps.Clone(x)
				z[k] = small
				out = append(out, z)
			}
		}
	case []any:
		for i := range x {
			out = append(out, slices.Delete(slices.Clone(x), i, i+1))
			for _, small := range crashSmaller(x[i]) {
				z := slices.Clone(x)
				z[i] = small
				out = append(out, z)
			}
		}
	}
	return out
}
