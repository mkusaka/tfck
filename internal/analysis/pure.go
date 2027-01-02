package analysis

import (
	"crypto/sha256"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/marks"
	"github.com/zclconf/go-cty/cty"
)

// pureValues keeps the values of locals that depend on nothing but literals,
// files of their module, small known inputs, and other such locals. Each root, each case and each
// call evaluates a module again, and utility modules build large tables. The key
// is the content, so copies of a module share them.
type pureValues struct{ entries sync.Map }

type pureKey [sha256.Size]byte

type pureValue struct {
	val   cty.Value
	exact cty.Type
}

// pureLocal evaluates a local, or returns what another evaluation found. A value
// is kept only if it is known, and if there was nothing to report about it.
func (m *module) pureLocal(k string, d *decl) cty.Value {
	key, ok := m.fingerprint(k)
	found := m.shared(key, ok, func() pureValue {
		v := m.eval(d.expr, nil)
		return pureValue{v, m.exactType(d.expr, nil, 0)}
	})
	d.exact = found.exact
	return found.val
}

// pureCondition does the same for a condition.
func (m *module) pureCondition(e hcl.Expression, vars bindings) cty.Value {
	eval := func() pureValue { return pureValue{val: m.eval(e, vars)} }
	if len(vars) > 0 {
		return eval().val
	}
	key, ok := m.expressionFingerprint(e)
	return m.shared(key, ok, eval).val
}

func (m *module) shared(key pureKey, pure bool, eval func() pureValue) pureValue {
	if !pure || m.Trace || m.dormant || m.validating {
		return eval()
	}
	if x, ok := m.Disk.pure.entries.Load(key); ok {
		return x.(pureValue)
	}
	before := m.reported
	found := eval()
	// Cases report less, so their silence proves nothing.
	if m.assume == nil && m.reported == before && !found.val.ContainsMarked() && found.val.IsWhollyKnown() {
		m.Disk.pure.entries.Store(key, found)
	}
	return found
}

// fingerprint hashes all that the value of a local depends on, if it is pure.
func (m *module) fingerprint(k string) (pureKey, bool) {
	if p, ok := m.prints[k]; ok {
		return p, p != pureKey{}
	}
	if m.prints == nil {
		m.prints = map[string]pureKey{}
	}
	m.prints[k] = pureKey{} // A cycle is not pure.
	d := m.items[k]
	if d == nil || d.deferred {
		return pureKey{}, false
	}
	if strings.HasPrefix(k, "var.") {
		return m.inputFingerprint(k, d)
	}
	if !strings.HasPrefix(k, "local.") {
		return pureKey{}, false
	}
	out, ok := m.expressionFingerprint(d.expr)
	if ok {
		m.prints[k] = out
	}
	return out, ok
}

func (m *module) expressionFingerprint(x hcl.Expression) (pureKey, bool) {
	e, ok := x.(hclsyntax.Expression)
	if !ok || m.syntaxMemo == nil {
		return pureKey{}, false
	}
	syntax := m.syntaxOf(e)
	src := m.sources[e.Range().Filename]
	if syntax.providerCalls || !e.Range().CanSliceBytes(src) || templateReads.Match(e.Range().SliceBytes(src)) {
		return pureKey{}, false
	}
	h := sha256.New()
	if inInstalledModule(e.Range().Filename) {
		h.Write([]byte("installed\x00")) // Advice about such code is left out.
	}
	h.Write(e.Range().SliceBytes(src))
	paths := 0
	for _, tr := range syntax.variables {
		if tr.RootName() == "path" {
			paths++
			continue
		}
		key := referenceKey(tr)
		p, ok := m.fingerprint(key)
		if !ok {
			return pureKey{}, false
		}
		h.Write([]byte("\x00" + key + "\x00"))
		h.Write(p[:])
	}
	names, inputs, ok := moduleFiles(e)
	for _, key := range inputs { // file(var.name) reads nothing if there is no name.
		ok = ok && m.items[key] != nil && m.items[key].done && m.items[key].val.IsNull()
	}
	if !ok || len(names) != paths {
		return pureKey{}, false // A path can end up in the value.
	}
	for _, name := range names {
		sum, err := m.Disk.fileFingerprint(filepath.Join(m.rootDir, m.dir, filepath.FromSlash(name)))
		if err != nil {
			return pureKey{}, false
		}
		h.Write([]byte("\x00" + name + "\x00"))
		h.Write(sum[:])
	}
	var out pureKey
	h.Sum(out[:0])
	return out, true
}

// A template that templatestring renders can read files as well. In source it
// has an escaped sequence, such as "$${file(name)}".
var (
	fileCall      = regexp.MustCompile(`file\w*\s*\(`)
	templateReads = regexp.MustCompile(`(?s)(\$\$|%%)\{.*file\w*\s*\(`)
)

// fileFingerprint hashes a file that contains no template that reads files.
func (d *Disk) fileFingerprint(name string) (pureKey, error) {
	return once(&d.prints, name, func() (pureKey, error) {
		b, err := d.ReadFile(name)
		if err == nil && fileCall.Match(b) {
			err = errors.New("calls a file function")
		}
		return sha256.Sum256(b), err
	})
}

// inputFingerprint covers the declaration of an input and its value, if that is
// small and known.
func (m *module) inputFingerprint(k string, d *decl) (pureKey, bool) {
	body, ok := d.block.Body.(*hclsyntax.Body)
	if !ok || d.active || !body.SrcRange.CanSliceBytes(m.sources[body.SrcRange.Filename]) {
		return pureKey{}, false
	}
	v := m.resolve(k)
	if v.ContainsMarked() || !v.IsWhollyKnown() || fileCall.MatchString(v.GoString()) || !v.IsNull() && v.CanIterateElements() && v.LengthInt() > 16 {
		return pureKey{}, false
	}
	h := sha256.New()
	h.Write(body.SrcRange.SliceBytes(m.sources[body.SrcRange.Filename]))
	h.Write([]byte("\x00" + v.GoString()))
	var out pureKey
	h.Sum(out[:0])
	m.prints[k] = out
	return out, true
}

// moduleFiles lists the files in file("${path.module}/name"), and the inputs in
// file(var.name). It is not ok if a function can read anything else.
func moduleFiles(e hclsyntax.Expression) (names, inputs []string, ok bool) {
	ok = true
	_ = hclsyntax.VisitAll(e, func(n hclsyntax.Node) hcl.Diagnostics {
		call, isCall := n.(*hclsyntax.FunctionCallExpr)
		if !isCall {
			return nil
		}
		switch name := strings.TrimPrefix(call.Name, "core::"); {
		case name == "file" || name == "filebase64" || strings.HasPrefix(name, "filesha") || name == "filemd5" || strings.HasPrefix(name, "filebase64sha"):
			if len(call.Args) != 1 {
				ok = false
				return nil
			}
			if ref, isRef := call.Args[0].(*hclsyntax.ScopeTraversalExpr); isRef && ref.Traversal.RootName() == "var" && len(ref.Traversal) == 2 {
				inputs = append(inputs, referenceKey(ref.Traversal))
				return nil
			}
			text, isText := call.Args[0].(*hclsyntax.TemplateExpr)
			if !isText || len(text.Parts) != 2 {
				ok = false
				return nil
			}
			at, isPath := text.Parts[0].(*hclsyntax.ScopeTraversalExpr)
			rest, isLiteral := text.Parts[1].(*hclsyntax.LiteralValueExpr)
			if !isPath || !isLiteral || rest.Val.Type() != cty.String || at.Traversal.RootName() != "path" || len(at.Traversal) != 2 || traversalName(at.Traversal[1]) != "module" {
				ok = false
				return nil
			}
			names = append(names, rest.Val.AsString())
		case strings.HasPrefix(name, "file") || name == "templatefile" || name == "abspath" || name == "pathexpand":
			ok = false
		}
		return nil
	})
	return names, inputs, ok
}

// clean reports whether no value that an expression refers to can have marks
// about its elements. It looks at each declaration once.
func (m *module) clean(e hcl.Expression, vars bindings) bool {
	if m.session == nil || m.syntaxMemo == nil {
		return false
	}
	for _, tr := range m.syntaxOf(e).variables {
		root := tr.RootName()
		if v, ok := vars[root]; ok {
			if marks.HasPayload(v) {
				return false
			}
			continue
		}
		if root == "path" || root == "terraform" {
			continue
		}
		key := referenceKey(tr)
		if v, ok := vars[key]; ok && key != "" {
			if marks.HasPayload(v) {
				return false
			}
			continue
		}
		d := m.items[key]
		if d == nil || !d.done || root == "module" {
			return false
		}
		payload, known := m.payloads[key] // Cases share the declarations, so not there.
		if !known {
			if m.payloads == nil {
				m.payloads = map[string]bool{}
			}
			payload = marks.HasPayload(d.val)
			m.payloads[key] = payload
		}
		if payload {
			return false
		}
	}
	return true
}
