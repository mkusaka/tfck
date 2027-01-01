package crosscheck

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

type diffFiles map[string]string

// Nonterminals have small domains so that two independent subexpressions can
// meet at a conversion, an index, a key collision, or a condition.
func diffExpressions(r *rand.Rand) []string {
	n, m := r.Intn(5), r.Intn(5)
	num := fmt.Sprint(n)
	other := fmt.Sprint(m)
	word := []string{`"a"`, `"b"`, `""`, `"1"`, `"true"`}[n]
	choose := func(xs ...string) string { return xs[r.Intn(len(xs))] }
	atom := func() string { return choose(num, other, word, "true", "false", "null") }
	object := fmt.Sprintf("{a=%s, %s=%s, b=%s}", atom(), choose("a", "b", `"a"`, `("b")`, "c"), atom(), atom())
	list := fmt.Sprintf("[%s, %s, %s]", atom(), atom(), atom())
	bind := choose("v", "k", "var", "local")
	key := choose(`"a"`, `"b"`, `"missing"`)
	guard := choose("true", "false", `tostring(true)`, `tostring(false)`, `tostring(1 == 1)`, `tostring(1)`, `null`, `1`)
	index := choose("0", "1", "3", "null", `"1"`)
	attempt := choose(list+"["+index+"]", object+"["+key+"]", "tonumber("+word+")", atom())
	group := choose("", "...")
	return []string{
		fmt.Sprintf(`%s ? %s : %s`, guard, atom(), atom()),
		choose("tostring", "tonumber", "tobool", "tolist", "toset", "tomap") + "(" + choose(atom(), list, object) + ")",
		fmt.Sprintf(`[for k, %s in %s : %s if %s]`, bind, choose(list, object), bind, choose("true", "false", bind+" != null", guard)),
		fmt.Sprintf(`{for k, %s in %s : %s => %s%s if %s}`, bind, choose(list, object), choose("tostring(k)", `"x"`), bind, group, choose("true", bind+" != null")),
		fmt.Sprintf(`[for %s in %s : [for %s in [%s] : %s]]`, bind, list, bind, bind, bind),
		choose("null", atom(), list, "(true ? null : [1])") + "[*]",
		fmt.Sprintf(`"%%{for k, %s in %s}(${k}:${%s})%%{endfor}"`, bind, choose(list, object), bind),
		fmt.Sprintf(`try(%s, %s, %s)`, attempt, atom(), atom()),
		"can(" + attempt + ")",
		fmt.Sprintf(`lookup(%s, %s, %s)`, object, key, atom()),
		fmt.Sprintf(`coalesce(%s, %s, %s)`, atom(), atom(), atom()),
		fmt.Sprintf(`coalescelist(%s, %s, %s)`, choose("[]", list), list, choose("[]", list)),
		fmt.Sprintf(`(%s) %s (%s)`, atom(), choose("+", "-", "*", "/", "%", "==", "!=", "<", "&&", "||"), atom()),
		object + "[" + key + "]",
		list + "[" + index + "]",
		fmt.Sprintf(`try(%s, %s)`, choose("("+attempt+")", "lookup("+object+", "+key+", null)"), choose(attempt, atom())),
	}
}

// diffDeep nests operators and functions without regard to types, since most of
// the rules for conversions only show where unlike values meet.
func diffDeep(r *rand.Rand, depth int, names []string) string {
	pick := func(xs ...string) string { return xs[r.Intn(len(xs))] }
	if depth == 0 || r.Intn(6) == 0 {
		return pick(append([]string{"0", "1", "2.5", "-1", `"a"`, `"b"`, `""`, `"1"`, `"true"`, "true", "false", "null", "[]", "{}", `"é"`, "1e3"}, names...)...)
	}
	sub := func(more ...string) string {
		return diffDeep(r, depth-1, append(append([]string{}, names...), more...))
	}
	switch r.Intn(13) {
	case 0:
		return "(" + sub() + " ? " + sub() + " : " + sub() + ")"
	case 1:
		return "(" + sub() + pick(" + ", " - ", " * ", " / ", " % ", " == ", " != ", " < ", " <= ", " > ", " >= ", " && ", " || ") + sub() + ")"
	case 2:
		return pick("!", "-") + "(" + sub() + ")"
	case 3:
		return "[" + sub() + ", " + sub() + "]"
	case 4:
		return "{ a = " + sub() + ", " + pick("a", "b", "(true)", "1") + " = " + sub() + " }"
	case 5:
		return "[for " + pick("v", "k, v", "v, v") + " in " + sub() + " : " + sub("v", "v", "v.a") + pick("", " if "+sub("v")) + "]"
	case 6:
		return "{ for k, v in " + sub() + " : " + pick("k", "v", sub("k", "v")) + " => " + sub("v", "k") + pick("", "...") + " }"
	case 7:
		return "(" + sub() + ")" + pick("[0]", "[1]", `["a"]`, ".a", "[*]", "[*].a", ".*.a")
	case 8:
		return `"${` + sub() + `}` + pick("", "x", "-${1}", "$${") + `"`
	case 9:
		return `"%{if ` + sub() + `}a%{else}${` + sub() + `}%{endif}"`
	case 10:
		return pick("try", "coalesce", "merge", "concat", "max", "min", "setunion", "setintersection", "coalescelist") + "(" + sub() + ", " + sub() + ")"
	case 11:
		return pick("contains", "lookup", "element", "join", "split", "trimprefix", "trimsuffix", "startswith", "format", "formatlist", "chunklist", "setsubtract", "setproduct", "zipmap", "range", "pow", "parseint", "index", "matchkeys", "strcontains") + "(" + sub() + ", " + sub() + pick("", "", ", "+sub()) + ")"
	}
	return pick("can", "length", "keys", "values", "flatten", "compact", "distinct", "reverse", "sort", "one", "sum", "alltrue", "anytrue", "transpose", "upper", "lower", "title", "trimspace", "chomp", "strrev", "abs", "ceil", "floor", "signum", "jsonencode", "jsondecode", "yamlencode", "tostring", "tonumber", "tobool", "tolist", "toset", "tomap", "issensitive", "nonsensitive", "sensitive", "base64encode", "md5", "urlencode", "range") + "(" + sub() + ")"
}

func diffGenerated(r *rand.Rand, step int) (good, mixed []diffFiles) {
	exprs := diffExpressions(r)
	// A protected expression batch exercises evaluation even when candidates
	// fail dynamically; the raw batch also exercises validation and diagnostics.
	for i, e := range exprs {
		good = append(good, diffFiles{"__.tf": fmt.Sprintf("locals { __ = try((%s), \"fallback\") }\noutput \"__\" { value = local.__ }\n", e)})
		if i%4 == step%4 {
			mixed = append(mixed, diffFiles{"__.tf": "output \"__\" { value = " + e + " }\n"})
		}
	}
	for i := range 24 {
		e := diffDeep(r, 1+r.Intn(3), nil)
		good = append(good, diffFiles{"__.tf": "output \"__\" {\n value = try(nonsensitive(sensitive(" + e + ")), \"fallback\")\n}\n"})
		if i < 6 {
			mixed = append(mixed, diffFiles{"__.tf": "output \"__\" { value = " + e + " }\n"})
		}
	}
	pick := func(xs ...string) string { return xs[r.Intn(len(xs))] }
	condition := pick("true", "false", "tostring(true)", "tostring(false)", "tostring(2 < 3)", "null", "1")
	post := pick("self.input != null", "self.output != null", "self.input == null", "tostring(self.input != null)")
	validation := pick("var.__ >= 0", "tostring(var.__ >= 0)", "var.__ == null", "try(var.__ > 0, false)")
	variable := fmt.Sprintf(`variable "__" {
  type = number
  default = %s
  nullable = %s
  variable_validation
}
`, pick("0", "2", "null", `"2"`), pick("true", "false"))
	conditionBlock := func(kind, e string) string {
		return fmt.Sprintf("%s {\n condition = %s\n error_message = \"condition reached\"\n}\n", kind, e)
	}
	variable = strings.Replace(variable, "variable_validation\n", conditionBlock("validation", validation), 1)
	status := pick("count = 2", `count = "1"`, "count = 0", `for_each = {a=1, b=2}`, `for_each = toset(["a", "a"])`, `for_each = toset(["a", null])`)
	instance := "count.index"
	if strings.HasPrefix(status, "for_each") {
		instance = "each.value"
	}
	mixed = append(mixed,
		diffFiles{"__.tf": variable + "output \"__\" { value = var.__ }\n"},
		diffFiles{"__.tf": "resource \"terraform_data\" \"__\" {\n " + status + "\n input = " + instance + "\n lifecycle {\n" + conditionBlock("precondition", condition) + conditionBlock("postcondition", post) + " }\n}\noutput \"__\" { value = [for item in terraform_data.__ : item.input] }\n"},
		diffFiles{"__.tf": "output \"__\" {\n value = 1\n" + conditionBlock("precondition", condition) + "}\n"},
		diffFiles{"__.tf": "check \"__\" {\n" + conditionBlock("assert", condition) + "}\n"},
	)
	mark := pick("sensitive", "ephemeral")
	marked := fmt.Sprintf("variable \"__\" {\n type = string\n default = \"a\"\n %s = true\n}\n", mark)
	mixed = append(mixed, diffFiles{"__.tf": marked + "output \"__\" {\n value = " + pick("var.__", "{item=var.__}", "length([var.__])", "nonsensitive(var.__)", "ephemeralasnull([var.__])", "tostring(var.__)") + "\n sensitive = " + pick("true", "false") + "\n}\n"})

	// Vary both a migrated address and its instance shape without any state.
	moveFrom := pick("terraform_data.___old", "terraform_data.___old[0]", "terraform_data.__", "terraform_data.___gone")
	moveTo := pick("terraform_data.__", "terraform_data.__[0]", "terraform_data.__[1]")
	mixed = append(mixed, diffFiles{"__.tf": "resource \"terraform_data\" \"__\" { count = 1 }\nmoved {\n from = " + moveFrom + "\n to = " + moveTo + "\n}\nremoved {\n from = " + pick("terraform_data.___gone", "terraform_data.__") + "\n lifecycle { destroy = false }\n}\n"})
	// terraform_data has no ordinary nested blocks. A dynamic provisioner
	// attempts to generate a special block; the empty collection tests validation.
	mixed = append(mixed, diffFiles{"__.tf": "resource \"terraform_data\" \"__\" {\n dynamic \"provisioner\" {\n for_each = " + pick("[]", "[1]", "null") + "\n content {}\n }\n}\n"})

	typeAndInput := [][2]string{{"number", `"3"`}, {"list(string)", `[1, true]`}, {"object({a=optional(string, \"a\")})", `{b=2}`}, {"map(number)", `{a=2,b=3}`}}
	pair := typeAndInput[r.Intn(len(typeAndInput))]
	good = append(good, diffFiles{
		"__.tf":      "module \"__\" {\n source = \"./__\"\n input = " + pair[1] + "\n}\noutput \"__\" { value = module.__.value }\n",
		"__/main.tf": "variable \"input\" {\n type = " + pair[0] + "\n nullable = false\n}\noutput \"value\" { value = var.input }\n",
	})

	// A closed boolean input space lets the oracle check symbolic reachability
	// exhaustively, without treating an overridable default as a proof.
	base := diffFiles{"__.tf": "variable \"__\" {\n type = bool\n nullable = false\n default = " + pick("true", "false") + "\n}\n"}
	in := pick(`(var.__ ? {a="a"} : {})["a"]`, `var.__ ? "a" : null`, `var.__ ? "" : "a"`)
	arm := func() string { return pick(`"a"`, `"b"`, `""`, `null`) }
	locals := pick("try("+in+", "+arm()+", "+arm()+")", `({a=`+arm()+`, a=`+pick(arm(), in)+`}).a`, `var.__ ? `+arm()+` : `+arm())
	base["__.tf"] += "locals { __ = " + locals + " }\noutput \"__\" { value = length(local.__) }\n"
	good = append(good, base)
	return
}

func diffTestFile(r *rand.Rand) diffFiles {
	pick := func(xs ...string) string { return xs[r.Intn(len(xs))] }
	text := pick("", "test { parallel = true }\n", "test { parallel = false }\n")
	for i := range 2 + r.Intn(2) {
		text += fmt.Sprintf("run \"r%d\" {\n command = plan\n", i)
		text += pick("", " parallel = true\n", " parallel = false\n")
		text += pick("", " state_key = \"a\"\n", " state_key = \"b\"\n")
		expr := pick(`"a"`, `"b"`, `run.r0.value`, `run.r1.value`)
		text += " variables {\n word = " + expr + "\n }\n"
		text += " assert {\n condition = " + pick(`output.value == var.word`, `output.value == "a"`, `tostring(output.value == var.word)`) + "\n error_message = \"unexpected run output\"\n }\n}\n"
	}
	return diffFiles{"__.tftest.hcl": text}
}

const diffTestRoot = `variable "word" {
  type = string
  default = "a"
}
output "value" { value = var.word }
`

// Reuse declaration/expression combinations from examples and testdata, with
// generated defaults for required inputs. Strip provider and module blocks;
// neither the corpus nor deletion candidates are allowed to start plugins.
func diffCorpus(t *testing.T) []diffFiles {
	t.Helper()
	var out []diffFiles
	for _, root := range []string{"../../examples", "../../internal"} {
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".tf") || root == "../../internal" && !strings.Contains(filepath.ToSlash(path), "/testdata/") {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			file, ds := hclsyntax.ParseConfig(src, path, hcl.InitialPos)
			if ds.HasErrors() {
				return nil
			}
			var text string
			for _, b := range file.Body.(*hclsyntax.Body).Blocks {
				switch b.Type {
				case "locals", "output":
					text += string(b.Range().SliceBytes(src)) + "\n"
				case "variable":
					if b.Body.Attributes["default"] == nil {
						var fallback = "null"
						if a := b.Body.Attributes["type"]; a != nil {
							typ := string(a.Expr.Range().SliceBytes(src))
							switch {
							case strings.HasPrefix(typ, "map("), strings.HasPrefix(typ, "object("):
								fallback = "{}"
							case strings.HasPrefix(typ, "list("), strings.HasPrefix(typ, "set("):
								fallback = "[]"
							case typ == "number":
								fallback = "1"
							case typ == "string":
								fallback = `"a"`
							}
						}
						part := string(b.Range().SliceBytes(src))
						open := b.OpenBraceRange.End.Byte - b.Range().Start.Byte
						text += part[:open] + "\n default = " + fallback + "\n" + part[open:len(part)-1] + "\n}\n"
					} else {
						text += string(b.Range().SliceBytes(src)) + "\n"
					}
				}
			}
			if text != "" {
				out = append(out, diffFiles{"main.tf": text})
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func diffName(files diffFiles, name string) diffFiles {
	out := diffFiles{}
	for k, v := range files {
		out[strings.ReplaceAll(k, "__", name)] = strings.ReplaceAll(v, "__", name)
	}
	return out
}
