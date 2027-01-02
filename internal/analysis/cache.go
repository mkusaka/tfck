package analysis

import (
	"crypto/sha256"
	"slices"
	"strings"
	"sync"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// SyntaxCache is optional and shared by editor snapshots. Reuse syntax only.
// Content equality never implies equal values, inputs or provider metadata.
type SyntaxCache struct {
	mu      sync.Mutex
	entries map[string]parsed
	bytes   int
}
type parsed struct {
	hash        [32]byte
	size        int
	file        *hcl.File
	diagnostics hcl.Diagnostics
	literals    map[*hclsyntax.Body][]literalBinding
}

// syntaxMemo keeps facts about syntax nodes that evaluation asks for again and
// again. An analysis shares it with its cases, which run in parallel.
type syntaxMemo struct {
	attributes sync.Map // *hclsyntax.Body: hcl.Attributes
	blocks     sync.Map // blocksOf: hcl.Blocks
	content    sync.Map // contentOf: bodyContent
	expr       sync.Map // hclsyntax.Expression: exprSyntax
	pure       sync.Map // hclsyntax.Expression: pureSyntax
}

type blocksOf struct {
	body *hclsyntax.Body
	name string
}

type contentOf struct {
	body   *hclsyntax.Body
	schema *hcl.BodySchema
}

type bodyContent struct {
	content     *hcl.BodyContent
	diagnostics hcl.Diagnostics
}

type exprSyntax struct {
	variables     []hcl.Traversal
	providerCalls bool
}

// attributes returns a shared map. Callers must not change it.
func (s *syntaxMemo) attributesOf(body hcl.Body) hcl.Attributes {
	native, ok := body.(*hclsyntax.Body)
	if !ok {
		return attributes(body)
	}
	if a, ok := s.attributes.Load(native); ok {
		return a.(hcl.Attributes)
	}
	a := attributes(body)
	s.attributes.Store(native, a)
	return a
}

// blocksOf returns a shared slice. Callers must not change it.
func (s *syntaxMemo) blocksOf(body hcl.Body, name string) hcl.Blocks {
	native, ok := body.(*hclsyntax.Body)
	if !ok {
		return blocks(body, name)
	}
	key := blocksOf{native, name}
	if b, ok := s.blocks.Load(key); ok {
		return b.(hcl.Blocks)
	}
	b := slices.Clip(blocks(body, name))
	s.blocks.Store(key, b)
	return b
}

// contentOf keeps the content for schemas that are package variables.
func (s *syntaxMemo) contentOf(body hcl.Body, schema *hcl.BodySchema) (*hcl.BodyContent, hcl.Diagnostics) {
	native, ok := body.(*hclsyntax.Body)
	if !ok {
		return body.Content(schema)
	}
	key := contentOf{native, schema}
	if c, ok := s.content.Load(key); ok {
		return c.(bodyContent).content, c.(bodyContent).diagnostics
	}
	content, ds := body.Content(schema)
	s.content.Store(key, bodyContent{content, ds})
	return content, ds
}

func (s *syntaxMemo) syntaxOf(e hcl.Expression) exprSyntax {
	native, ok := e.(hclsyntax.Expression)
	if ok {
		// Wrappers can be values that a map cannot hold.
		switch e.(type) {
		case *hclsyntax.ScopeTraversalExpr, *hclsyntax.RelativeTraversalExpr, *hclsyntax.FunctionCallExpr, *hclsyntax.ConditionalExpr,
			*hclsyntax.TemplateExpr, *hclsyntax.TemplateWrapExpr, *hclsyntax.ObjectConsExpr, *hclsyntax.TupleConsExpr, *hclsyntax.ForExpr,
			*hclsyntax.BinaryOpExpr, *hclsyntax.UnaryOpExpr, *hclsyntax.IndexExpr, *hclsyntax.SplatExpr, *hclsyntax.ParenthesesExpr:
		default:
			ok = false
		}
	}
	if ok {
		if x, found := s.expr.Load(native); found {
			return x.(exprSyntax)
		}
	}
	x := exprSyntax{variables: e.Variables()}
	visitProviderCalls(e, func(call *hclsyntax.FunctionCallExpr) {
		x.providerCalls = x.providerCalls || strings.HasPrefix(call.Name, "provider::")
	})
	if ok {
		s.expr.Store(native, x)
	}
	return x
}

func (c *SyntaxCache) parse(name string, src []byte, parse func() (*hcl.File, hcl.Diagnostics)) parsed {
	const maxBytes = 8 << 20
	if c == nil || len(src) > maxBytes {
		f, ds := parse()
		return parsed{file: f, diagnostics: ds}
	}
	digest := sha256.Sum256(src)
	c.mu.Lock()
	entry, found := c.entries[name]
	c.mu.Unlock()
	if found && entry.hash == digest && entry.size == len(src) && entry.file != nil && entry.file.Body != nil {
		return entry
	}
	f, ds := parse()
	entry = parsed{digest, len(src), f, ds, indexLiterals(f)}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil || len(c.entries) >= 512 || c.bytes+len(src) > maxBytes {
		c.entries = map[string]parsed{}
		c.bytes = 0
	}
	c.bytes += len(src) - c.entries[name].size
	c.entries[name] = entry
	return entry
}

// Literal values are part of the syntax tree. They never inspect inputs,
// providers, functions or other declarations. Bind them once per unchanged
// file, leaving all dependent evaluation and trace state revision-local.
type literalBinding struct {
	key   string
	value decl
}

func literal(e hcl.Expression) *hclsyntax.LiteralValueExpr {
	if s, ok := e.(*hclsyntax.TemplateExpr); ok && s.IsStringLiteral() {
		e = s.Parts[0]
	}
	lit, _ := e.(*hclsyntax.LiteralValueExpr)
	return lit
}

func indexLiterals(f *hcl.File) map[*hclsyntax.Body][]literalBinding {
	if f == nil {
		return nil
	}
	body, ok := f.Body.(*hclsyntax.Body)
	if !ok {
		return nil
	}
	var index map[*hclsyntax.Body][]literalBinding
	for _, block := range body.Blocks {
		if block.Type != "locals" || len(block.Body.Blocks) != 0 {
			continue
		}
		attrs := block.Body.Attributes
		var literals []literalBinding
		for name, a := range attrs {
			lit := literal(a.Expr)
			if lit == nil {
				continue
			}
			if literals == nil {
				literals = make([]literalBinding, 0, min(len(attrs), 16))
			}
			literals = append(literals, literalBinding{key: "local." + name, value: decl{expr: a.Expr, pos: a.Expr.Range(), val: lit.Val, done: true, exact: lit.Val.Type()}})
		}
		if len(literals) != 0 {
			if index == nil {
				index = map[*hclsyntax.Body][]literalBinding{}
			}
			index[block.Body] = literals
		}
	}
	return index
}
