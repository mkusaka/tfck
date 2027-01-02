package crosscheck

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"
	ctyjson "github.com/zclconf/go-cty/cty/json"
)

type metaEdit struct {
	lo, hi int
	text   string
}

type metaPos struct {
	file string
	byte int
}

type metaRewrite struct {
	files  metaTree
	pos    map[string][]metaPos // Per byte, back to the original input.
	coarse bool                 // JSON and string encodings can map to the containing statement only.
}

func metaParse(name, text string) *hclsyntax.Body {
	f, ds := hclsyntax.ParseConfig([]byte(text), name, hcl.InitialPos)
	if ds.HasErrors() {
		return nil
	}
	return f.Body.(*hclsyntax.Body)
}

func metaWriteEdit(r hcl.Range, text string) metaEdit {
	return metaEdit{r.Start.Byte, r.End.Byte, text}
}

// Map inserted and replaced bytes to the start of their original span. Unchanged
// bytes keep their identity, even if a block moves to another file.
func (w *metaRewrite) put(name, from, text string, start int, edits []metaEdit) {
	slices.SortStableFunc(edits, func(a, b metaEdit) int { return cmp.Or(cmp.Compare(a.lo, b.lo), cmp.Compare(a.hi, b.hi)) })
	var buf strings.Builder
	var loc []metaPos
	copyText := func(lo, hi int) {
		buf.WriteString(text[lo:hi])
		for i := lo; i < hi; i++ {
			loc = append(loc, metaPos{from, start + i})
		}
	}
	last := 0
	for _, e := range edits {
		if e.lo < last || e.hi > len(text) {
			panic(fmt.Sprintf("overlapping metamorphic edits: %v after %d", e, last))
		}
		copyText(last, e.lo)
		buf.WriteString(e.text)
		for i := range len(e.text) {
			loc = append(loc, metaPos{from, start + e.lo + min(i, max(0, e.hi-e.lo-1))})
		}
		last = e.hi
	}
	copyText(last, len(text))
	w.files[name] += buf.String()
	w.pos[name] = append(w.pos[name], loc...)
}

func metaWalk(body *hclsyntax.Body, attr func(*hclsyntax.Attribute, *hclsyntax.Block), block func(*hclsyntax.Block)) {
	var walk func(*hclsyntax.Body, *hclsyntax.Block)
	walk = func(body *hclsyntax.Body, parent *hclsyntax.Block) {
		for _, k := range slices.Sorted(maps.Keys(body.Attributes)) {
			attr(body.Attributes[k], parent)
		}
		for _, b := range body.Blocks {
			block(b)
			walk(b.Body, b)
		}
	}
	walk(body, nil)
}

// metaStatic tells whether the language takes an argument as written. The same
// names are common in the blocks of providers, where they are ordinary values.
func metaStatic(name, parent string) bool {
	names := map[string]string{
		"": "", "variable": "type", "output": "depends_on", "module": "source version providers depends_on",
		"resource": "provider depends_on", "data": "provider depends_on", "ephemeral": "provider depends_on", "action": "provider",
		"lifecycle": "ignore_changes replace_triggered_by", "action_trigger": "events actions on_failure", "provisioner": "when on_failure",
		"moved": "from to", "removed": "from", "import": "to provider", "provider": "version", "dynamic": "iterator",
		"run": "command expect_failures providers", "plan_options": "mode target replace refresh",
	}
	own, known := names[parent]
	if slices.Contains([]string{"terraform", "required_providers", "mock_provider", "override_resource", "override_data", "override_module"}, parent) {
		return true
	}
	return known && slices.Contains(strings.Fields(own), name)
}

func metaParent(b *hclsyntax.Block) string {
	if b == nil {
		return ""
	}
	return b.Type
}

func metaRewrites(src metaTree, how, target, fresh string) metaRewrite {
	w := metaRewrite{files: metaTree{}, pos: map[string][]metaPos{}, coarse: how == "json" || how == "strings"}
	if how == "split" || how == "join" || how == "reverse" {
		return metaLayout(src, how, w)
	}
	resources := map[string]bool{}
	for name, text := range src {
		if b := metaParse(name, text); b != nil && strings.HasSuffix(name, ".tf") {
			for _, block := range b.Blocks {
				if block.Type == "resource" && len(block.Labels) == 2 {
					resources[path.Dir(name)+":"+strings.Join(block.Labels, ".")] = true
				}
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(src)) {
		text := src[name]
		b := metaParse(name, text)
		if b == nil || !metaNative(name) || (strings.Contains(text, "tfck:ignore") && (how == "json" || how == "comments")) {
			w.put(name, name, text, 0, nil)
			continue
		}
		if how == "json" {
			j := metaJSON{file: name, src: text}
			j.body(b, "", b.SrcRange.Start.Byte)
			if !j.bad {
				newName := strings.TrimSuffix(name, ".hcl") + ".json"
				w.files[newName], w.pos[newName] = j.out.String(), j.pos
				continue
			}
		}
		var edits []metaEdit
		metaWalk(b, func(a *hclsyntax.Attribute, parent *hclsyntax.Block) {
			switch how {
			case "rename":
				// A root input is internal to this closed workspace; rename also its assignments in input/test files.
				if a.Name == target && (strings.HasSuffix(name, ".tfvars") || parent != nil && parent.Type == "variables") {
					edits = append(edits, metaWriteEdit(a.NameRange, fresh))
				}
				if path.Dir(name) != "." && strings.HasSuffix(name, ".tf") {
					return
				}
				for _, tr := range a.Expr.Variables() {
					if len(tr) >= 2 && tr.RootName() == "var" {
						if step, ok := tr[1].(hcl.TraverseAttr); ok && step.Name == target {
							// TraverseAttr includes the dot.
							r := step.SourceRange()
							start := r.End.Byte - len(target)
							edits = append(edits, metaEdit{start, r.End.Byte, fresh})
						}
					}
				}
			case "long":
				if metaStatic(a.Name, metaParent(parent)) || !strings.HasSuffix(name, ".tf") {
					return
				}
				for _, tr := range a.Expr.Variables() {
					if len(tr) >= 2 {
						if step, ok := tr[1].(hcl.TraverseAttr); ok && resources[path.Dir(name)+":"+tr.RootName()+"."+step.Name] {
							i := tr[0].SourceRange().Start.Byte
							edits = append(edits, metaEdit{i, i, "resource."})
						}
					}
				}
			case "parens", "operand":
				if !metaStatic(a.Name, metaParent(parent)) {
					if how == "parens" {
						edits = append(edits, metaParen(a.Expr, text)...)
					} else {
						edits = append(edits, metaOperands(a.Expr, text)...)
					}
				}
			case "comments":
				i := a.NameRange.Start.Byte
				edits = append(edits, metaEdit{i, i, "  /* layout */ "})
			case "strings":
				if !metaStatic(a.Name, metaParent(parent)) {
					if s, ok := metaString(text, a.Expr); ok {
						edits = append(edits, metaWriteEdit(a.Expr.Range(), s))
					}
				}
			}
		}, func(b *hclsyntax.Block) {
			if how == "rename" && b.Type == "variable" && path.Dir(name) == "." && len(b.Labels) == 1 && b.Labels[0] == target {
				r := b.LabelRanges[0]
				edits = append(edits, metaWriteEdit(r, fmt.Sprintf("%q", fresh)))
			}
			if how == "comments" {
				i := b.TypeRange.Start.Byte
				edits = append(edits, metaEdit{i, i, "\n/* layout */\n"})
			}
			if how == "defaults" {
				var fields []string
				switch b.Type {
				case "variable":
					if strings.HasSuffix(name, ".tf") {
						fields = []string{"nullable = true", "sensitive = false"}
					}
				case "output":
					fields = []string{"sensitive = false"}
				}
				for _, field := range fields {
					if b.Body.Attributes[strings.Fields(field)[0]] == nil {
						i := b.OpenBraceRange.End.Byte
						edits = append(edits, metaEdit{i, i, "\n  " + field + "\n"})
						if b.OpenBraceRange.End.Line == b.CloseBraceRange.Start.Line {
							i = b.CloseBraceRange.Start.Byte
							edits = append(edits, metaEdit{i, i, "\n"})
						}
					}
				}
			}
		})
		if how == "locals" && strings.HasSuffix(name, ".tf") && !strings.HasSuffix(name, "override.tf") {
			edits = metaLocals(b, name, text, resources)
		}
		if how == "defaults" && strings.HasSuffix(name, ".tftest.hcl") && !slices.ContainsFunc(b.Blocks, func(b *hclsyntax.Block) bool { return b.Type == "test" }) {
			edits = append(edits, metaEdit{len(text), len(text), "\ntest { parallel = false }\n"})
		}
		// Multiple traversals can originate in the same key; only edit each source span once.
		edits = slices.Compact(edits)
		w.put(name, name, text, 0, edits)
	}
	return w
}

func metaParen(e hclsyntax.Expression, text string) []metaEdit {
	r := e.Range()
	end := ")"
	if strings.HasPrefix(text[r.Start.Byte:r.End.Byte], "<<") {
		end = "\n)" // A heredoc terminator has its own line.
	}
	return []metaEdit{{r.Start.Byte, r.Start.Byte, "("}, {r.End.Byte, r.End.Byte, end}}
}

func metaOperands(expr hclsyntax.Expression, text string) []metaEdit {
	var edits []metaEdit
	_ = hclsyntax.VisitAll(expr, func(n hclsyntax.Node) hcl.Diagnostics {
		var operands []hclsyntax.Expression
		switch x := n.(type) {
		case *hclsyntax.BinaryOpExpr:
			operands = []hclsyntax.Expression{x.LHS, x.RHS}
		case *hclsyntax.UnaryOpExpr:
			operands = []hclsyntax.Expression{x.Val}
		case *hclsyntax.ConditionalExpr:
			operands = []hclsyntax.Expression{x.Condition, x.TrueResult, x.FalseResult}
		case *hclsyntax.FunctionCallExpr:
			operands = x.Args
		case *hclsyntax.ForExpr:
			operands = []hclsyntax.Expression{x.CollExpr, x.ValExpr, x.KeyExpr, x.CondExpr}
		case *hclsyntax.TupleConsExpr:
			operands = x.Exprs
		case *hclsyntax.ObjectConsExpr:
			for _, i := range x.Items {
				operands = append(operands, i.ValueExpr)
			}
		case *hclsyntax.IndexExpr:
			operands = []hclsyntax.Expression{x.Collection, x.Key}
		case *hclsyntax.RelativeTraversalExpr:
			operands = []hclsyntax.Expression{x.Source}
		}
		for _, e := range operands {
			if e != nil {
				if _, synthetic := e.(*hclsyntax.AnonSymbolExpr); !synthetic {
					edits = append(edits, metaParen(e, text)...)
				}
			}
		}
		return nil
	})
	return edits
}

func metaString(text string, e hclsyntax.Expression) (string, bool) {
	r := e.Range()
	raw := text[r.Start.Byte:r.End.Byte]
	if strings.HasPrefix(raw, "<<") {
		v, ds := e.Value(nil)
		if !ds.HasErrors() && v.Type() == cty.String && !v.IsNull() {
			return string(hclwrite.TokensForValue(v).Bytes()), true
		}
	}
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		if tail, ok := strings.CutSuffix(raw[1:len(raw)-1], `\n`); ok && !strings.Contains(tail, `\`) && !strings.Contains(tail, "META_TEXT") && strings.TrimSpace(strings.SplitN(text[r.End.Byte:], "\n", 2)[0]) == "" {
			return "<<META_TEXT\n" + tail + "\nMETA_TEXT", true
		}
		if v, ds := e.Value(nil); !ds.HasErrors() && v.Type() == cty.String && !v.IsNull() {
			return `"${` + raw + `}"`, true
		}
	}
	return "", false
}

func metaLayout(src metaTree, how string, w metaRewrite) metaRewrite {
	type chunk struct {
		name       string
		start, end int
	}
	groups := map[string][]chunk{}
	for _, name := range slices.Sorted(maps.Keys(src)) {
		text := src[name]
		b := metaParse(name, text)
		if b == nil || !strings.HasSuffix(name, ".tf") || name == "override.tf" || strings.HasSuffix(name, "/override.tf") || strings.HasSuffix(name, "_override.tf") || strings.Contains(text, "tfck:ignore") || len(b.Attributes) != 0 {
			w.put(name, name, text, 0, nil)
			continue
		}
		for _, block := range b.Blocks {
			r := block.Range()
			groups[path.Dir(name)] = append(groups[path.Dir(name)], chunk{name, r.Start.Byte, r.End.Byte})
		}
	}
	for dir, blocks := range groups {
		if how == "reverse" {
			slices.Reverse(blocks)
		}
		for i, b := range blocks {
			name := path.Join(dir, "meta_join.tf")
			if how == "split" {
				name = path.Join(dir, fmt.Sprintf("meta_%03d.tf", i))
			}
			w.put(name, b.name, src[b.name][b.start:b.end], b.start, []metaEdit{{b.end - b.start, b.end - b.start, "\n"}})
		}
	}
	return w
}

// HCL's JSON mapping permits ordered block arrays, including repeated blocks of
// the same type. Keep the HCL statement anchor for every generated property.
type metaJSON struct {
	file, src string
	out       strings.Builder
	pos       []metaPos
	bad       bool
}

func (j *metaJSON) add(s string, at int) {
	j.out.WriteString(s)
	for range len(s) {
		j.pos = append(j.pos, metaPos{j.file, at})
	}
}

func metaJSONQuote(s string) string { b, _ := json.Marshal(s); return string(b) }

func (j *metaJSON) body(b *hclsyntax.Body, parent string, start int) {
	j.add("{\n", start)
	n := 0
	prop := func(s string, at int) {
		if n > 0 {
			j.add(",\n", at)
		}
		n++
		j.add(metaJSONQuote(s)+": ", at)
	}
	for _, k := range slices.Sorted(maps.Keys(b.Attributes)) {
		a := b.Attributes[k]
		at := a.NameRange.Start.Byte
		prop(k, at)
		j.add(j.expr(a.Expr, k, parent), at)
	}
	groups := map[string][]*hclsyntax.Block{}
	var order []string
	for _, child := range b.Blocks {
		if groups[child.Type] == nil {
			order = append(order, child.Type)
		}
		groups[child.Type] = append(groups[child.Type], child)
	}
	for _, k := range order {
		group := groups[k]
		at := group[0].TypeRange.Start.Byte
		prop(k, at)
		if len(group) > 1 {
			j.add("[", at)
		}
		for i, child := range group {
			at := child.TypeRange.Start.Byte
			if i > 0 {
				j.add(",\n", at)
			}
			for _, label := range child.Labels {
				j.add("{"+metaJSONQuote(label)+": ", at)
			}
			j.body(child.Body, child.Type, at)
			for range child.Labels {
				j.add("}", at)
			}
		}
		if len(group) > 1 {
			j.add("]", at)
		}
	}
	j.add("\n}", start)
}

func (j *metaJSON) expr(e hclsyntax.Expression, name, parent string) string {
	r := e.Range()
	raw := j.src[r.Start.Byte:r.End.Byte]
	if metaStatic(name, parent) {
		if v, ds := e.Value(nil); !ds.HasErrors() && !v.IsNull() && name != "depends_on" {
			if encoded, err := ctyjson.Marshal(v, v.Type()); err == nil {
				return string(encoded)
			}
		}
		if _, object := e.(*hclsyntax.ObjectConsExpr); object {
			j.bad = true // configuration_aliases, next to the source of a provider.
		}
		if name == "depends_on" || name == "ignore_changes" || name == "replace_triggered_by" || name == "expect_failures" || name == "events" || name == "target" || name == "replace" || name == "actions" || name == "configuration_aliases" {
			if x, ok := e.(*hclsyntax.TupleConsExpr); ok {
				var items []string
				for _, item := range x.Exprs {
					r := item.Range()
					text := j.src[r.Start.Byte:r.End.Byte]
					if v, ds := item.Value(nil); !ds.HasErrors() && v.Type() == cty.String && !v.IsNull() {
						text = v.AsString()
					}
					items = append(items, metaJSONQuote(text))
				}
				return "[" + strings.Join(items, ",") + "]"
			}
		}
		if name == "providers" {
			j.bad = true // shortcut: provider remapping requires a traversal-valued JSON object; add that grammar when exercised.
		}
		return metaJSONQuote(raw)
	}
	if v, ds := e.Value(nil); !ds.HasErrors() {
		if _, literal := e.(*hclsyntax.LiteralValueExpr); literal && json.Valid([]byte(raw)) {
			return raw // Preserve original numeric spelling.
		}
		if raw[0] == '"' || strings.HasPrefix(raw, "<<") || parent == "variable" && name == "default" || strings.HasSuffix(j.file, ".tfvars") || parent == "backend" {
			encoded, err := ctyjson.Marshal(v, v.Type())
			if err == nil {
				if v.Type() == cty.String && !v.IsNull() && !(parent == "variable" && name == "default") && !strings.HasSuffix(j.file, ".tfvars") && parent != "backend" {
					return metaJSONQuote(strings.NewReplacer("${", "$${", "%{", "%%{").Replace(v.AsString()))
				}
				return string(encoded)
			}
		}
	}
	if strings.HasPrefix(raw, `"`) && strings.HasSuffix(raw, `"`) {
		// Re-encode the template body; JSON decoding removes one level of escaping.
		var decoded string
		if json.Unmarshal([]byte(raw), &decoded) == nil {
			return metaJSONQuote(decoded)
		}
	}
	if strings.Contains(raw, "<<") {
		j.bad = true // shortcut: leave interpolated heredocs native until their JSON template text can be mapped.
	}
	return metaJSONQuote("${" + raw + "}")
}

// metaLocals moves the values of arguments to local values. What depends on an
// instance or an iterator stays.
func metaLocals(b *hclsyntax.Body, name, text string, resources map[string]bool) (edits []metaEdit) {
	var moved strings.Builder
	n := 0
	known := func(tr hcl.Traversal) bool {
		if slices.Contains([]string{"var", "local", "module", "data"}, tr.RootName()) {
			return true
		}
		if len(tr) < 2 {
			return false
		}
		step, ok := tr[1].(hcl.TraverseAttr)
		return ok && resources[path.Dir(name)+":"+tr.RootName()+"."+step.Name]
	}
	for _, block := range b.Blocks {
		if block.Type != "resource" && block.Type != "data" && block.Type != "module" {
			continue
		}
		if block.Body.Attributes["count"] != nil || block.Body.Attributes["for_each"] != nil {
			continue // A local value is evaluated even if there is no instance.
		}
		var iterated []hcl.Range
		metaWalk(block.Body, func(*hclsyntax.Attribute, *hclsyntax.Block) {}, func(b *hclsyntax.Block) {
			if b.Type == "dynamic" {
				iterated = append(iterated, b.Range())
			}
		})
		own := strings.Join(block.Labels, ".")
		metaWalk(&hclsyntax.Body{Blocks: hclsyntax.Blocks{block}}, func(a *hclsyntax.Attribute, parent *hclsyntax.Block) {
			kind := metaParent(parent)
			refs := a.Expr.Variables()
			if metaStatic(a.Name, kind) || len(refs) == 0 || slices.ContainsFunc(iterated, func(r hcl.Range) bool { return r.Overlaps(a.SrcRange) }) || slices.Contains([]string{"lifecycle", "provisioner", "connection", "precondition", "postcondition", "action_trigger", "condition", "dynamic", "content"}, kind) {
				return
			}
			for _, tr := range refs {
				if !known(tr) || strings.HasPrefix(text[tr.SourceRange().Start.Byte:tr.SourceRange().End.Byte], own) {
					return
				}
			}
			r := a.Expr.Range()
			fresh := fmt.Sprintf("meta_%s_%d", strings.NewReplacer(".", "_", "-", "_").Replace(name), n)
			n++
			edits = append(edits, metaWriteEdit(r, "local."+fresh))
			fmt.Fprintf(&moved, "\nlocals {\n  %s = %s\n}\n", fresh, text[r.Start.Byte:r.End.Byte])
		}, func(*hclsyntax.Block) {})
	}
	if moved.Len() > 0 {
		edits = append(edits, metaEdit{len(text), len(text), moved.String()})
	}
	return edits
}
