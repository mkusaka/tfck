package provider

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"path"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Neither a schema nor any validation request says which arguments replace a
// resource. Only a plan does, but the provider's source declares most of them:
// ForceNew: true in the older SDK and RequiresReplace() in the newer framework.
//
// The reader below looks for map literals whose keys are the argument names of
// a resource type, so it does not depend on how a provider registers its
// types. It parses the source without running it, and leaves out whatever it
// cannot decide.

const (
	maxSourceArchive = 512 << 20
	maxSourceTotal   = 2 << 30
	maxSourceFile    = 8 << 20
)

var errProviderSource = errors.New("cannot read the provider's source")

type sourcePackage struct {
	consts     map[string]string
	funcs      map[string]*sourceFunc
	mentions   map[string]bool // Resource types named in the package.
	candidates []sourceSchema
}

type sourceFile struct {
	dir, name string
	syntax    *ast.File
	imports   map[string]string
	mentions  map[string]bool
}

type sourceFunc struct {
	decl *ast.FuncDecl
	file *sourceFile
}

type sourceSchema struct {
	file   *sourceFile
	fields map[string]sourceFact
}

type sourceFact int

const (
	noField sourceFact = iota
	keepsResource
	replacesResource
	undecided
	outputField // Set by the provider alone.
)

type providerSource struct {
	module   string
	packages map[string]*sourcePackage
}

var quotedType = regexp.MustCompile(`"([a-z][a-z0-9]*_[a-z0-9_]+)"`)

// replacingArguments reads a gzipped source tree. The arguments maps each
// resource type to the arguments that a configuration can set.
func replacingArguments(ctx context.Context, archive io.Reader, arguments map[string][]string) (map[string][]string, error) {
	z, err := gzip.NewReader(io.LimitReader(archive, maxSourceArchive))
	if err != nil {
		return nil, errProviderSource
	}
	src := &providerSource{packages: map[string]*sourcePackage{}}
	var files []*sourceFile
	var mu sync.Mutex
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, runtime.GOMAXPROCS(0))
	set := token.NewFileSet()
	total := int64(0)
	for r := tar.NewReader(z); ; {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil || ctx.Err() != nil {
			return nil, errProviderSource
		}
		if total += h.Size; total > maxSourceTotal {
			return nil, errProviderSource
		}
		_, name, _ := strings.Cut(path.Clean(h.Name), "/") // Below the archive's own directory.
		if h.Typeflag != tar.TypeReg || h.Size > maxSourceFile || name != "go.mod" && (!strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go")) {
			continue
		}
		text, err := io.ReadAll(r)
		if err != nil {
			return nil, errProviderSource
		}
		if name == "go.mod" {
			for line := range strings.Lines(string(text)) {
				if module, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
					src.module = strings.Trim(module, "\" ")
				}
			}
			continue
		}
		if strings.HasPrefix(name, "vendor/") && !bytes.Contains(text, []byte("ForceNew")) {
			continue // Helpers that return a field are the only use of a dependency.
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			f, err := parser.ParseFile(set, name, text, parser.SkipObjectResolution)
			if err != nil {
				return
			}
			file := &sourceFile{dir: path.Dir(name), name: name, syntax: f, imports: map[string]string{}, mentions: map[string]bool{}}
			for _, i := range f.Imports {
				target, _ := strconv.Unquote(i.Path.Value)
				alias := path.Base(target)
				if i.Name != nil {
					alias = i.Name.Name
				}
				file.imports[alias] = target
			}
			for _, m := range quotedType.FindAllSubmatch(text, -1) {
				if arguments[string(m[1])] != nil {
					file.mentions[string(m[1])] = true
				}
			}
			mu.Lock()
			files = append(files, file)
			mu.Unlock()
		})
	}
	wg.Wait()
	slices.SortFunc(files, func(a, b *sourceFile) int { return strings.Compare(a.name, b.name) })
	for _, f := range files {
		src.declare(f)
	}
	for _, f := range files {
		if ctx.Err() != nil {
			return nil, errProviderSource
		}
		if !strings.HasPrefix(f.name, "vendor/") {
			src.collect(f)
		}
	}
	out := map[string][]string{}
	for typ, names := range arguments {
		if found := src.replacing(typ, names); len(found) > 0 {
			out[typ] = found
		}
	}
	return out, nil
}

func (s *providerSource) declare(f *sourceFile) {
	p := s.packages[f.dir]
	if p == nil {
		p = &sourcePackage{consts: map[string]string{}, funcs: map[string]*sourceFunc{}, mentions: map[string]bool{}}
		s.packages[f.dir] = p
	}
	maps.Copy(p.mentions, f.mentions)
	for _, d := range f.syntax.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				p.funcs[d.Name.Name] = &sourceFunc{d, f}
			}
		case *ast.GenDecl:
			if d.Tok != token.CONST {
				continue
			}
			for _, spec := range d.Specs {
				v, ok := spec.(*ast.ValueSpec)
				for i := 0; ok && i < len(v.Names) && i < len(v.Values); i++ {
					if lit, ok := v.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						p.consts[v.Names[i].Name], _ = strconv.Unquote(lit.Value)
					}
				}
			}
		}
	}
}

func (s *providerSource) imported(f *sourceFile, alias string) *sourcePackage {
	target := f.imports[alias]
	if p := s.packages[strings.TrimPrefix(target, s.module+"/")]; p != nil {
		return p
	}
	return s.packages["vendor/"+target]
}

// collect records the outermost schema literals of a file.
func (s *providerSource) collect(f *sourceFile) {
	ast.Inspect(f.syntax, func(n ast.Node) bool {
		x, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		if _, isMap := x.Type.(*ast.MapType); !isMap || len(x.Elts) == 0 {
			return true
		}
		fields, outputs := map[string]sourceFact{}, 0
		for _, e := range x.Elts {
			kv, ok := e.(*ast.KeyValueExpr)
			if !ok {
				return true
			}
			fact := s.field(f, kv.Value, 0)
			if fact == outputField {
				outputs++
			} else if name := s.name(f, kv.Key); fact != noField && name != "" {
				fields[name] = fact
			}
		}
		if len(fields) == 0 || 2*(len(fields)+outputs) < len(x.Elts) {
			return true
		}
		s.packages[f.dir].candidates = append(s.packages[f.dir].candidates, sourceSchema{f, fields})
		return false
	})
}

func (s *providerSource) name(f *sourceFile, e ast.Expr) string {
	switch x := e.(type) {
	case *ast.BasicLit:
		name, _ := strconv.Unquote(x.Value)
		return name
	case *ast.Ident:
		return s.packages[f.dir].consts[x.Name]
	case *ast.SelectorExpr:
		if alias, ok := x.X.(*ast.Ident); ok {
			if p := s.imported(f, alias.Name); p != nil {
				return p.consts[x.Sel.Name]
			}
		}
	}
	return ""
}

func (s *providerSource) field(f *sourceFile, e ast.Expr, depth int) sourceFact {
	if u, ok := e.(*ast.UnaryExpr); ok {
		e = u.X
	}
	switch x := e.(type) {
	case *ast.CompositeLit:
		return literalField(x)
	case *ast.CallExpr:
		var callee *sourceFunc
		switch fun := x.Fun.(type) {
		case *ast.Ident:
			callee = s.packages[f.dir].funcs[fun.Name]
		case *ast.SelectorExpr:
			if alias, ok := fun.X.(*ast.Ident); ok {
				if p := s.imported(f, alias.Name); p != nil {
					callee = p.funcs[fun.Sel.Name]
				}
			}
		}
		if callee == nil || callee.decl.Body == nil || depth > 4 {
			return undecided
		}
		fact := noField
		ast.Inspect(callee.decl.Body, func(n ast.Node) bool {
			if _, nested := n.(*ast.FuncLit); nested {
				return false
			}
			if ret, ok := n.(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
				if got := s.field(callee.file, ret.Results[0], depth+1); fact == noField {
					fact = got
				} else if fact != got {
					fact = undecided
				}
			}
			return true
		})
		if fact == noField {
			return undecided
		}
		return fact
	}
	return noField
}

func literalField(x *ast.CompositeLit) sourceFact {
	fact, isField, settable, computed := keepsResource, false, false, false
	for _, e := range x.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			return noField
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok {
			return noField
		}
		switch key.Name {
		case "Required", "Optional":
			isField, settable = true, true
		case "Computed":
			isField, computed = true, true
		case "Type", "CustomType", "ElementType", "NestedObject", "Attributes":
			isField = true
		case "ForceNew":
			if v, ok := kv.Value.(*ast.Ident); ok && v.Name == "true" {
				fact = replacesResource
			} else if !ok || v.Name != "false" {
				fact = undecided
			}
		case "PlanModifiers":
			ast.Inspect(kv.Value, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok {
					if sel.Sel.Name == "RequiresReplace" {
						fact = replacesResource
					} else if strings.HasPrefix(sel.Sel.Name, "RequiresReplace") && fact == keepsResource {
						fact = undecided // It depends on the values.
					}
				}
				return true
			})
		}
	}
	switch {
	case !isField:
		return noField
	case computed && !settable:
		return outputField
	}
	return fact
}

// replacing picks the literal that describes a type. Several resources of one
// service often look alike, so a file that names the type comes first, and
// candidates of equal rank must agree.
func (s *providerSource) replacing(typ string, names []string) []string {
	arguments := make(map[string]bool, len(names))
	for _, name := range names {
		arguments[name] = true
	}
	_, short, _ := strings.Cut(typ, "_")
	type ranked struct {
		schema sourceSchema
		score  float64
	}
	var all []ranked
	best := 0.0
	// Small providers build type names at run time, so none is written out.
	unnamed := !slices.ContainsFunc(slices.Collect(maps.Values(s.packages)), func(p *sourcePackage) bool { return p.mentions[typ] })
	for dir, p := range s.packages {
		if len(p.candidates) == 0 || !unnamed && !p.mentions[typ] && !s.mentionedAbove(dir, typ) {
			continue
		}
		for _, c := range p.candidates {
			shared := 0
			for name := range c.fields {
				if arguments[name] {
					shared++
				}
			}
			overlap := float64(shared) / float64(len(arguments)+len(c.fields)-shared)
			base := path.Base(c.file.name)
			named := c.file.mentions[typ] || strings.Contains(c.file.name, short)
			if overlap < 0.5 || unnamed && (overlap < 0.9 || !strings.Contains(base, short)) || !named && overlap < 0.75 || strings.Contains(c.file.name, "migrat") || strings.Contains(base, "data_source") {
				continue
			}
			score := overlap
			if c.file.mentions[typ] {
				score += 0.3
			}
			if strings.Contains(c.file.name, short) {
				score += 0.1
			}
			all = append(all, ranked{c, score})
			best = max(best, score)
		}
	}
	var out []string
	for _, name := range names {
		replaces, known := true, false
		for _, r := range all {
			if r.score < best-0.05 {
				continue
			}
			known = true
			replaces = replaces && r.schema.fields[name] == replacesResource
		}
		if known && replaces {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// mentionedAbove covers providers that register a type one or two directories
// above its implementation.
func (s *providerSource) mentionedAbove(dir, typ string) bool {
	for range 2 {
		dir = path.Dir(dir)
		if p := s.packages[dir]; p != nil && p.mentions[typ] {
			return true
		}
	}
	return false
}
