// Package document finds Terraform examples in Markdown and completes them, so
// that an excerpt can be analyzed like a configuration.
package document

import (
	"bytes"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// Example is one fenced code block.
type Example struct {
	// Source has the lines of the page, and only blanks outside the block, so
	// that positions in it are positions in the page.
	Source []byte
	// Assumed declares what the example refers to and leaves out.
	Assumed []byte
	// Addresses are the resources in Assumed by the place that refers to them.
	Addresses map[string]hcl.Range
	// Files are calls that read a file, which a page does not have.
	Files []File
}

// File is a call like file("x").
type File struct {
	Name string
	At   hcl.Range
}

// AssumedName is the file with the declarations of Assumed.
const AssumedName = "tfck-assumed.tf"

var (
	fence     = regexp.MustCompile("^([ \t>]*)(`{3,}|~{3,})[ \t]*([A-Za-z0-9_+-]*)")
	blockLine = regexp.MustCompile(`(?m)^[ \t]*(resource|data|ephemeral|module|provider|variable|output|locals|terraform|import|moved|removed|check|action)\b[^=\n]*\{`)
	// Blocks of other languages that share the syntax.
	otherLine = regexp.MustCompile(`(?m)^[ \t]*(list|run|component|deployment|deployment_group|identity_token|store|stack|mock_provider|mock_resource|mock_data)\b[^=\n]*\{`)
	ellipsis  = regexp.MustCompile(`(?m)^[ \t]*(\.\.\.|…)[ \t]*\r?$`)
	languages = []string{"hcl", "terraform", "tf"}
)

// Examples returns the blocks of Terraform code in a page. Excerpts without a
// whole block of the language are left out. Declared lists what any of them
// declares.
//
// SourceOf completes the source of a provider that an example does not name.
func Examples(name string, page []byte, sourceOf func(string) string) (examples []Example, declared map[string]bool) {
	declared = map[string]bool{}
	var bodies []*hclsyntax.Body
	chosen := map[string]string{} // The provider argument by type, such as google-beta.
	for _, src := range sources(page) {
		if !blockLine.Match(src) || otherLine.Match(src) {
			continue
		}
		src = ellipsis.ReplaceAllFunc(src, func(line []byte) []byte { return bytes.Repeat([]byte(" "), len(line)) })
		e := Example{Source: src}
		var body *hclsyntax.Body
		if f, _ := hclsyntax.ParseConfig(src, name, hcl.InitialPos); f != nil {
			body, _ = f.Body.(*hclsyntax.Body)
		}
		if body != nil {
			for key := range declarations(body) {
				declared[key] = true
			}
			for _, b := range body.Blocks {
				if a := b.Body.Attributes["provider"]; a != nil && len(b.Labels) == 2 {
					if t, ds := hcl.AbsTraversalForExpr(a.Expr); !ds.HasErrors() {
						chosen[b.Type+"."+b.Labels[0]] = t.RootName()
					}
				}
			}
		}
		examples, bodies = append(examples, e), append(bodies, body)
	}
	for i, body := range bodies {
		if body != nil {
			examples[i].complete(body, sourceOf, chosen)
		}
	}
	return examples, declared
}

// sources blanks everything but one block in each result.
func sources(page []byte) (out [][]byte) {
	var b bytes.Buffer
	marker, wanted, indent := "", false, ""
	before := 0
	for line := range bytes.SplitAfterSeq(page, []byte("\n")) {
		m := fence.FindSubmatch(line)
		switch {
		case marker == "" && m != nil:
			marker, indent = string(m[2]), string(m[1])
			wanted = slices.Contains(languages, strings.ToLower(string(m[3])))
			b.Reset()
			b.WriteString(strings.Repeat("\n", before+1))
		case marker != "" && m != nil && bytes.HasPrefix(m[2], []byte(marker)) && len(m[3]) == 0:
			if wanted {
				out = append(out, bytes.Clone(b.Bytes()))
			}
			marker = ""
		case marker != "":
			if n := len(indent); strings.Contains(indent, ">") && bytes.HasPrefix(line, []byte(indent)) {
				b.WriteString(strings.Repeat(" ", n))
				b.Write(line[n:])
			} else {
				b.Write(line)
			}
		}
		before++
	}
	return out
}

func declarations(body *hclsyntax.Body) map[string]bool {
	out := map[string]bool{}
	for _, b := range body.Blocks {
		switch {
		case b.Type == "resource" && len(b.Labels) == 2:
			out[strings.Join(b.Labels, ".")] = true
		case (b.Type == "data" || b.Type == "ephemeral") && len(b.Labels) == 2:
			out[b.Type+"."+strings.Join(b.Labels, ".")] = true
		case b.Type == "variable" && len(b.Labels) == 1:
			out["var."+b.Labels[0]] = true
		case b.Type == "module" && len(b.Labels) == 1:
			out["module."+b.Labels[0]] = true
		case b.Type == "locals":
			for name := range b.Body.Attributes {
				out["local."+name] = true
			}
		}
	}
	return out
}

var readers = map[string]bool{"file": true, "templatefile": true, "filebase64": true, "filemd5": true, "filesha1": true, "filesha256": true, "filesha512": true, "filebase64sha256": true, "filebase64sha512": true}

// complete declares the variables, resources and data sources that an example
// refers to without declaring them.
func (e *Example) complete(body *hclsyntax.Body, sourceOf func(string) string, chosen map[string]string) {
	known := declarations(body)
	functions := map[string]bool{} // Providers whose functions are called.
	index := map[string]string{}   // How the instances are selected.
	e.Addresses = map[string]hcl.Range{}
	visit := func(n hclsyntax.Node) hcl.Diagnostics {
		if call, ok := n.(*hclsyntax.FunctionCallExpr); ok {
			if readers[strings.TrimPrefix(call.Name, "core::")] && len(call.Args) > 0 {
				e.Files = append(e.Files, File{call.Name, call.Range()})
			}
			if parts := strings.Split(call.Name, "::"); len(parts) == 3 && parts[0] == "provider" {
				functions[parts[1]] = true
			}
		}
		x, ok := n.(*hclsyntax.ScopeTraversalExpr)
		if !ok {
			return nil
		}
		key, rest := address(x.Traversal)
		if key == "" || known[key] {
			return nil
		}
		// The arguments of a body are visited in any order.
		if first, seen := e.Addresses[key]; !seen || x.SrcRange.Start.Byte < first.Start.Byte {
			e.Addresses[key] = x.SrcRange
		}
		if len(rest) > 0 {
			if at, ok := rest[0].(hcl.TraverseIndex); ok {
				if at.Key.Type().FriendlyName() == "number" {
					index[key] = "count"
				} else if index[key] == "" {
					index[key] = "for_each"
				}
			}
		}
		return nil
	}
	for _, block := range body.Blocks {
		if block.Type != "moved" && block.Type != "removed" { // What they name is gone, or new.
			hclsyntax.VisitAll(block, visit)
		}
	}
	order := slices.Sorted(maps.Keys(e.Addresses))
	var b strings.Builder
	for _, key := range order {
		parts := strings.Split(key, ".")
		kind := "resource"
		switch parts[0] {
		case "var":
			fmt.Fprintf(&b, "variable %q {}\n", parts[1])
			continue
		case "data":
			kind, parts = "data", parts[1:]
		}
		fmt.Fprintf(&b, "%s %q %q {\n", kind, parts[0], parts[1])
		if name := chosen[kind+"."+parts[0]]; name != "" {
			fmt.Fprintf(&b, "  provider = %s\n", name)
		}
		if how := index[key]; how != "" {
			fmt.Fprintf(&b, "  %s = var.tfck-assumed\n", how)
		}
		b.WriteString("}\n")
	}
	if len(index) > 0 {
		b.WriteString("variable \"tfck-assumed\" {}\n")
	}
	locals := maps.Clone(functions)
	for key := range known {
		locals[providerOf(key)] = true
	}
	for _, key := range order {
		locals[providerOf(key)] = true
	}
	for _, block := range body.Blocks {
		if block.Type == "provider" && len(block.Labels) == 1 {
			locals[block.Labels[0]] = true
		}
	}
	for _, block := range body.Blocks {
		for _, required := range block.Body.Blocks {
			if block.Type == "terraform" && required.Type == "required_providers" {
				for name := range required.Body.Attributes {
					delete(locals, name)
				}
			}
		}
	}
	delete(locals, "")
	for _, name := range slices.Sorted(maps.Keys(locals)) {
		source := sourceOf(name)
		if source == "" && functions[name] {
			source = "hashicorp/" + name // Its functions need a declaration.
		}
		if source != "" {
			fmt.Fprintf(&b, "terraform {\n  required_providers {\n    %s = { source = %q }\n  }\n}\n", name, source)
		}
	}
	e.Assumed = []byte(b.String())
}

// providerOf returns the local name that the type of a resource starts with.
func providerOf(key string) string {
	kind, rest, _ := strings.Cut(key, ".")
	switch kind {
	case "var", "local", "module":
		return ""
	case "data", "ephemeral":
		kind, _, _ = strings.Cut(rest, ".")
	}
	name, _, _ := strings.Cut(kind, "_")
	return name
}

// address splits a reference to a variable, a resource or a data source. The
// types of a provider have an underscore, and iterators of dynamic blocks are
// named after arguments, so a resource needs an attribute or an index as well.
func address(t hcl.Traversal) (key string, rest hcl.Traversal) {
	var names []string
	for _, step := range t {
		switch step := step.(type) {
		case hcl.TraverseRoot:
			names = append(names, step.Name)
		case hcl.TraverseAttr:
			names = append(names, step.Name)
		}
		if len(names) == 3 || len(names) == 2 && names[0] != "data" {
			break
		}
		if _, ok := step.(hcl.TraverseIndex); ok {
			return "", nil
		}
	}
	switch {
	case len(names) < 2:
		return "", nil
	case names[0] == "data":
		if len(names) < 3 {
			return "", nil
		}
	case names[0] != "var" && (!strings.Contains(names[0], "_") || names[1] == "key" || names[1] == "value"):
		return "", nil
	}
	return strings.Join(names, "."), t[len(names):]
}
