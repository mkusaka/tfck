package analysis

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	hjson "github.com/hashicorp/hcl/v2/json"
	"github.com/mkusaka/tfck/internal/marks"
	"github.com/zclconf/go-cty/cty"
)

// pureValues keeps the values of locals that depend on nothing but literals,
// files of their module, small known inputs, resources with equal values, and
// other such locals. Each root, each case and each call evaluates a module again,
// and utility modules build large tables. The key is the content, so copies of a
// module share them.
type pureValues struct{ entries sync.Map }

type pureKey [sha256.Size]byte

type pureValue struct {
	val      cty.Value
	exact    cty.Type
	unmarked bool // Known to have no marks.
}

// pureEntry is a value that one analysis computes while others wait for it. It
// never waits for itself: the key covers all that the value depends on.
type pureEntry struct {
	done chan struct{}
	pureValue
	usable bool
}

// pureLocal evaluates a local, or returns what another evaluation found. A value
// is kept only if there was nothing to report about it.
func (m *module) pureLocal(k string, d *decl) cty.Value {
	key, ok := m.fingerprint(k)
	found := m.shared(key, ok, func() pureValue {
		v := m.eval(d.expr, nil)
		return pureValue{val: v, exact: m.exactType(d.expr, nil, 0)}
	})
	d.exact = found.exact
	if found.unmarked {
		if m.payloads == nil {
			m.payloads = map[string]bool{}
		}
		m.payloads[k] = false // See clean. Large tables take long to search.
	}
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
	// Cases report less, so their silence proves nothing.
	var entry *pureEntry
	if m.assume == nil {
		own := &pureEntry{done: make(chan struct{})}
		x, loaded := m.Disk.shared().pure.entries.LoadOrStore(key, own)
		if !loaded {
			defer close(own.done)
			before := m.reported
			found := eval()
			found.unmarked = !found.val.ContainsMarked()
			own.pureValue, own.usable = found, m.reported == before && found.unmarked
			return found
		}
		entry = x.(*pureEntry)
	} else if x, ok := m.Disk.shared().pure.entries.Load(key); ok {
		entry = x.(*pureEntry)
	} else {
		return eval()
	}
	<-entry.done
	// Comments that ignore findings need to see each unknown value.
	if !entry.usable || len(m.ignores) > 0 && !entry.val.IsWhollyKnown() {
		return eval()
	}
	return entry.pureValue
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
		return m.resourceFingerprint(k, d)
	}
	out, ok := m.expressionFingerprint(d.expr)
	if ok {
		m.prints[k] = out
	}
	return out, ok
}

func (m *module) expressionFingerprint(x hcl.Expression) (pureKey, bool) {
	e, ok := x.(hclsyntax.Expression)
	if !ok {
		return m.jsonFingerprint(x)
	}
	if m.syntaxMemo == nil {
		return pureKey{}, false
	}
	syntax := m.syntaxOf(e)
	if syntax.providerCalls {
		return pureKey{}, false
	}
	own := m.pureSyntaxOf(e, m.sources[e.Range().Filename])
	if !own.ok {
		return pureKey{}, false
	}
	h := sha256.New()
	h.Write(own.text[:])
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
	for _, key := range own.inputs { // file(var.name) reads nothing if there is no name.
		if m.items[key] == nil || !m.items[key].done || !m.items[key].val.IsNull() {
			return pureKey{}, false
		}
	}
	if len(own.names) != paths {
		return pureKey{}, false // A path can end up in the value.
	}
	for _, name := range own.names {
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

// pureSyntax is what the source of an expression says about its dependencies.
type pureSyntax struct {
	text          pureKey
	names, inputs []string // See moduleFiles.
	ok            bool
}

func (s *syntaxMemo) pureSyntaxOf(e hclsyntax.Expression, src []byte) pureSyntax {
	if x, ok := s.pure.Load(e); ok {
		return x.(pureSyntax)
	}
	var out pureSyntax
	if r := e.Range(); r.CanSliceBytes(src) {
		text := r.SliceBytes(src)
		if !(bytes.Contains(text, []byte("$${")) || bytes.Contains(text, []byte("%%{"))) || !templateReads.Match(text) {
			out.names, out.inputs, out.ok = moduleFiles(e)
			h := sha256.New()
			if inInstalledModule(r.Filename) {
				h.Write([]byte("installed\x00")) // Advice about such code is left out.
			}
			h.Write(text)
			h.Sum(out.text[:0])
		}
	}
	s.pure.Store(e, out)
	return out
}

// jsonFingerprint covers data in a JSON file. Anything with a template is left out.
func (m *module) jsonFingerprint(x hcl.Expression) (pureKey, bool) {
	src := m.sources[x.Range().Filename]
	if !hjson.IsJSONExpression(x) || !x.Range().CanSliceBytes(src) {
		return pureKey{}, false
	}
	text := x.Range().SliceBytes(src)
	if jsonTemplate.Match(text) {
		return pureKey{}, false
	}
	return sha256.Sum256(append([]byte("json\x00"), text...)), true
}

// A template that templatestring renders can read files as well. In source it
// has an escaped sequence, such as "$${file(name)}".
var (
	fileCall      = regexp.MustCompile(`file\w*\s*\(`)
	jsonTemplate  = regexp.MustCompile(`[$%]\{|\\u`) // Also an escaped sign.
	templateReads = regexp.MustCompile(`(?s)(\$\$|%%)\{.*file\w*\s*\(`)
)

// fileFingerprint hashes a file that contains no template that reads files.
func (d *Disk) fileFingerprint(name string) (pureKey, error) {
	b, err := d.ReadFile(name) // Each view has to see it.
	return once(&d.shared().prints, name, func() (pureKey, error) {
		err := err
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

// resourceFingerprint covers the source and the value of a resource, also if that
// is unknown: the same unknown value has the same consequences.
func (m *module) resourceFingerprint(k string, d *decl) (pureKey, bool) {
	if d.active || d.block == nil || d.block.Type != "resource" && d.block.Type != "data" {
		return pureKey{}, false
	}
	body, ok := d.block.Body.(*hclsyntax.Body)
	if !ok || !body.SrcRange.CanSliceBytes(m.sources[body.SrcRange.Filename]) {
		return pureKey{}, false
	}
	v := m.resolve(k)
	size := 200
	if d.invalid || v.ContainsMarked() || !smallType(v.Type(), &size) || !smallType(d.exact, &size) || !smallType(d.eachType, &size) {
		return pureKey{}, false
	}
	text := v.GoString()
	if fileCall.MatchString(text) {
		return pureKey{}, false
	}
	h := sha256.New()
	h.Write(body.SrcRange.SliceBytes(m.sources[body.SrcRange.Filename]))
	fmt.Fprintf(h, "\x00%s\x00%#v\x00%#v\x00%v %v %v", text, d.exact, d.eachType, d.virtual, d.nonNull, d.nonEmpty)
	var out pureKey
	h.Sum(out[:0])
	m.prints[k] = out
	return out, true
}

// smallType reports whether a type has few enough parts to print it often.
// Some resources have thousands.
func smallType(t cty.Type, left *int) bool {
	if *left--; *left < 0 {
		return false
	}
	switch {
	case t == cty.NilType:
	case t.IsCollectionType():
		return smallType(t.ElementType(), left)
	case t.IsObjectType():
		for _, a := range t.AttributeTypes() {
			if !smallType(a, left) {
				return false
			}
		}
	case t.IsTupleType():
		for _, e := range t.TupleElementTypes() {
			if !smallType(e, left) {
				return false
			}
		}
	}
	return true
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
