package source

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"io"
	"maps"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
)

// Fetch returns the Go files of one package of a module.
type Fetch func(ctx context.Context, mod module.Version, dir string) (map[string][]byte, error)

const (
	maxPackage = 32 << 20
	rangeSize  = 256 << 10
)

// Proxy reads single packages from the archives that the Go module proxy has,
// without downloading the rest. The list of files in the archive of an SDK takes
// megabytes, so each archive is opened once. The zero value is ready to use.
type Proxy struct{ archives sync.Map } // module.Version: func() (proxyArchive, error)

// proxyArchive holds the Go files of a module by directory.
type proxyArchive map[string][]*zip.File

func (p *Proxy) Package(ctx context.Context, mod module.Version, dir string) (map[string][]byte, error) {
	open, _ := p.archives.LoadOrStore(mod, sync.OnceValues(func() (proxyArchive, error) { return openArchive(ctx, mod) }))
	archive, err := open.(func() (proxyArchive, error))()
	if err != nil {
		return nil, err
	}
	out, total := map[string][]byte{}, int64(0)
	for _, f := range archive[path.Join(mod.String(), dir)] {
		if total += int64(f.UncompressedSize64); f.UncompressedSize64 > maxFile || total > maxPackage {
			return nil, nil // Trying again would not help.
		}
		body, err := f.Open()
		if err != nil {
			return nil, err
		}
		text, err := io.ReadAll(io.LimitReader(body, maxFile))
		body.Close()
		if err != nil {
			return nil, err
		}
		out[path.Base(f.Name)] = text
	}
	return out, nil
}

func openArchive(ctx context.Context, mod module.Version) (proxyArchive, error) {
	escaped, err := module.EscapePath(mod.Path)
	if err != nil {
		return nil, err
	}
	version, err := module.EscapeVersion(mod.Version)
	if err != nil {
		return nil, err
	}
	r := &rangeReader{ctx: ctx, url: "https://proxy.golang.org/" + escaped + "/@v/" + version + ".zip"}
	if _, err := r.chunk(0); err != nil {
		return nil, err
	}
	z, err := zip.NewReader(r, r.size.Load())
	if err != nil {
		return nil, errors.New("unexpected module archive")
	}
	archive := proxyArchive{}
	for _, f := range z.File {
		if dir, name := path.Split(f.Name); strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			dir = strings.TrimSuffix(dir, "/")
			archive[dir] = append(archive[dir], f)
		}
	}
	return archive, nil
}

// rangeReader is a file on a server, read in chunks. Each chunk is downloaded
// once, also if several readers ask for it at the same time.
type rangeReader struct {
	ctx    context.Context
	url    string
	size   atomic.Int64 // Known after the first chunk.
	chunks sync.Map     // int64: func() ([]byte, error)
}

func (r *rangeReader) chunk(n int64) ([]byte, error) {
	read, _ := r.chunks.LoadOrStore(n, sync.OnceValues(func() ([]byte, error) {
		b, err := r.download(n)
		for try := 0; err != nil && r.ctx.Err() == nil && try < 2; try++ {
			b, err = r.download(n)
		}
		return b, err
	}))
	return read.(func() ([]byte, error))()
}

func (r *rangeReader) download(n int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(r.ctx, http.MethodGet, r.url, nil)
	if err != nil {
		return nil, errors.New("invalid address")
	}
	req.Header.Set("User-Agent", "tfck")
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", n*rangeSize, (n+1)*rangeSize-1))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, errors.New("download failed")
	}
	defer res.Body.Close()
	_, total, _ := strings.Cut(res.Header.Get("Content-Range"), "/")
	size, err := strconv.ParseInt(total, 10, 64)
	if res.StatusCode != http.StatusPartialContent || err != nil || !r.size.CompareAndSwap(0, size) && size != r.size.Load() {
		return nil, fmt.Errorf("download failed with status %d", res.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, rangeSize))
	if err != nil || int64(len(b)) != min(rangeSize, size-n*rangeSize) {
		return nil, errors.New("download failed")
	}
	return b, nil
}

func (r *rangeReader) ReadAt(p []byte, at int64) (n int, err error) {
	for n < len(p) {
		if at >= r.size.Load() {
			return n, io.EOF
		}
		b, err := r.chunk(at / rangeSize)
		if err != nil {
			return n, err
		}
		k := copy(p[n:], b[at%rangeSize:])
		n, at = n+k, at+int64(k)
	}
	return n, nil
}

// requirements reads the versions of a provider's dependencies.
func requirements(text []byte) (name string, out []module.Version) {
	f, err := modfile.ParseLax("go.mod", text, nil)
	if err != nil || f.Module == nil {
		return "", nil
	}
	for _, r := range f.Require {
		out = append(out, r.Mod)
	}
	return f.Module.Mod.Path, out
}

// loadValues adds the packages of dependencies that validators refer to, for
// their lists of values. It reports whether all of them could be read.
func (s *reader) loadValues(ctx context.Context, files []*goFile, required []module.Version, fetch Fetch, parse func(name string, text []byte) *goFile) (complete bool) {
	wanted := map[string]module.Version{}
	for _, f := range files {
		if strings.HasPrefix(f.name, "vendor/") {
			continue
		}
		ast.Inspect(f.syntax, func(n ast.Node) bool {
			kv, ok := n.(*ast.KeyValueExpr)
			if !ok {
				return true
			}
			if key, ok := kv.Key.(*ast.Ident); !ok || key.Name != "ValidateFunc" && key.Name != "ValidateDiagFunc" && key.Name != "Validators" && key.Name != "CustomType" {
				return true
			}
			ast.Inspect(kv.Value, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				alias, ok := sel.X.(*ast.Ident)
				if !ok {
					return true
				}
				target := f.imports[alias.Name]
				if target == "" || target == validationPackage || strings.HasPrefix(target, frameworkPackages) || s.imported(f, alias.Name) != nil {
					return true
				}
				for _, r := range required {
					if (target == r.Path || strings.HasPrefix(target, r.Path+"/")) && len(r.Path) > len(wanted[target].Path) {
						wanted[target] = r
					}
				}
				return true
			})
			return true
		})
	}
	type result struct {
		target string
		files  map[string][]byte
		err    error
	}
	results := make([]result, len(wanted))
	slots := make(chan struct{}, 64)
	var wg sync.WaitGroup
	for i, target := range slices.Sorted(maps.Keys(wanted)) {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			mod := wanted[target]
			files, err := fetch(ctx, mod, strings.TrimPrefix(strings.TrimPrefix(target, mod.Path), "/"))
			results[i] = result{target, files, err}
		})
	}
	wg.Wait()
	complete = true
	for _, r := range results {
		complete = complete && r.err == nil
		for _, name := range slices.Sorted(maps.Keys(r.files)) {
			if file := parse("vendor/"+r.target+"/"+name, r.files[name]); file != nil {
				s.declare(file)
			}
		}
	}
	return complete
}

// listedValues reads the common form of a string enumeration:
// func (T) Values() []T { return []T{"a", "b"} }.
func listedValues(d *ast.FuncDecl) (typ string, values []ast.Expr) {
	if d.Recv == nil || len(d.Recv.List) != 1 || d.Name.Name != "Values" || len(d.Type.Params.List) != 0 || d.Body == nil || len(d.Body.List) != 1 {
		return "", nil
	}
	name, ok := d.Recv.List[0].Type.(*ast.Ident)
	if !ok {
		return "", nil
	}
	ret, ok := d.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return "", nil
	}
	list, ok := ret.Results[0].(*ast.CompositeLit)
	if !ok {
		return "", nil
	}
	return name.Name, list.Elts
}

// listed resolves the values of an enumeration, which can be constants.
func (s *reader) listed(p *goPackage, typ string) (out []string) {
	for _, v := range p.values[typ] {
		text, ok := s.text(v.in, v.expr)
		if !ok {
			return nil
		}
		out = append(out, text)
	}
	return out
}

// typeArgument splits F[T] in a call without arguments.
func typeArgument(e ast.Expr) (fun, typ ast.Expr) {
	if x, ok := e.(*ast.IndexExpr); ok {
		return x.X, x.Index
	}
	return e, nil
}

// valuesOf returns the enumeration that a type stands for.
func (s *reader) valuesOf(sc scope, typ ast.Expr) []string {
	switch x := typ.(type) {
	case *ast.Ident:
		if p := s.packages[sc.file.dir]; p != nil {
			return s.listed(p, x.Name)
		}
	case *ast.SelectorExpr:
		if alias, ok := x.X.(*ast.Ident); ok && !sc.file.locals[alias.Name] {
			if p := s.imported(sc.file, alias.Name); p != nil {
				return s.listed(p, x.Sel.Name)
			}
		}
	}
	return nil
}

// enumType returns the values that a custom type of the framework accepts, for
// F[T]() in which the value of the returned type checks T's list itself.
func (s *reader) enumType(sc scope, e ast.Expr) []string {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return nil
	}
	fun, typ := typeArgument(call.Fun)
	f := s.callee(sc.file, &ast.CallExpr{Fun: fun})
	if typ == nil || f == nil {
		return nil
	}
	p := s.packages[f.file.dir]
	valueType := p.methods[returnedType(f.decl)+".ValueType"]
	validate := p.methods[returnedType(valueType)+".ValidateAttribute"]
	if validate == nil || validate.Body == nil {
		return nil
	}
	values := s.valuesOf(sc, typ)
	if len(values) == 0 {
		return nil
	}
	return checkedEnumValues(validate, values)
}

// formatType returns the format that a custom type demands, for a variable such
// as ARNType = arnType{} whose value rejects everything else.
func (s *reader) formatType(sc scope, e ast.Expr) (Limit, bool) {
	v, ok := s.variable(sc, e)
	if !ok {
		return Limit{}, false
	}
	lit, ok := v.expr.(*ast.CompositeLit)
	p := s.packages[v.in.file.dir]
	if !ok || p == nil {
		return Limit{}, false
	}
	validate := p.methods[returnedType(p.methods[typeName(lit.Type)+".ValueType"])+".ValidateAttribute"]
	if validate == nil || validate.Body == nil || len(validate.Recv.List[0].Names) != 1 || len(validate.Type.Params.List) != 3 || len(validate.Type.Params.List[2].Names) != 1 {
		return Limit{}, false
	}
	receiver, response := validate.Recv.List[0].Names[0].Name, validate.Type.Params.List[2].Names[0].Name
	for _, stmt := range validate.Body.List {
		x, ok := stmt.(*ast.IfStmt)
		if !ok || x.Init != nil || x.Else != nil {
			return Limit{}, false
		}
		if enumReturns(x.Body) && enumGuard(x.Cond, receiver) {
			continue
		}
		// if !arn.IsARN(v.ValueString()) { an error }
		not, ok := x.Cond.(*ast.UnaryExpr)
		if !ok || not.Op != token.NOT || !enumError(x.Body.List, response) {
			return Limit{}, false
		}
		base, name, args := enumCall(not.X)
		if len(args) != 1 {
			return Limit{}, false
		}
		from, text, none := enumCall(args[0])
		format := parsers[p.origin[validate].imports[enumIdent(base)]+"."+name]
		return Limit{Kind: "format", Pattern: format}, format != "" && text == "ValueString" && len(none) == 0 && enumIdent(from) == receiver
	}
	return Limit{}, false
}

// checkedEnumValues matches an acceptance check followed by rejection, or a
// rejection guarded by a negative membership test.
// shortcut: only straight-line bindings and a top-level check, until more provider patterns need support.
func checkedEnumValues(d *ast.FuncDecl, values []string) []string {
	params := d.Type.Params.List
	if len(d.Recv.List[0].Names) != 1 || len(params) != 3 || len(params[2].Names) != 1 {
		return nil
	}
	receiver, response := d.Recv.List[0].Names[0].Name, params[2].Names[0].Name
	type binding struct {
		value bool
		list  []string
	}
	locals := map[string]binding{}
	isValue := func(e ast.Expr) bool {
		e = enumOperand(e)
		if id, ok := e.(*ast.Ident); ok {
			return locals[id.Name].value
		}
		base, name, args := enumCall(e)
		return (name == "ValueString" || name == "ValueEnum" || name == "Value") && len(args) == 0 && enumIdent(base) == receiver
	}
	var listOf func(ast.Expr) []string
	listOf = func(e ast.Expr) []string {
		if id, ok := ast.Unparen(e).(*ast.Ident); ok {
			return locals[id.Name].list
		}
		base, name, args := enumCall(e)
		if name == "Values" && len(args) == 0 && base != nil {
			return values
		}
		if name != "append" && name != "Append" && name != "AppendUnique" || len(args) < 2 {
			return nil
		}
		list := listOf(args[0])
		if list == nil {
			return nil
		}
		list = slices.Clone(list)
		for _, arg := range args[1:] {
			lit, ok := ast.Unparen(arg).(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return nil
			}
			text, err := strconv.Unquote(lit.Value)
			if err != nil {
				return nil
			}
			list = append(list, text)
		}
		return list
	}
	body := d.Body.List
	for i, stmt := range body {
		switch x := stmt.(type) {
		case *ast.AssignStmt:
			if len(x.Lhs) != 1 || len(x.Rhs) != 1 || x.Tok != token.DEFINE && x.Tok != token.ASSIGN {
				return nil
			}
			id := enumIdent(x.Lhs[0])
			if id == "" || id == receiver || id == response {
				return nil
			}
			if id != "_" {
				locals[id] = binding{isValue(x.Rhs[0]), listOf(x.Rhs[0])}
			}
			continue
		case *ast.RangeStmt:
			item, key := enumIdent(x.Value), enumIdent(x.Key)
			if item == "" || item == "_" || item == receiver || key == receiver || len(x.Body.List) != 1 {
				return nil
			}
			match, ok := x.Body.List[0].(*ast.IfStmt)
			if !ok || match.Init != nil || match.Else != nil || !enumReturns(match.Body) {
				return nil
			}
			eq, ok := ast.Unparen(match.Cond).(*ast.BinaryExpr)
			if !ok || eq.Op != token.EQL {
				return nil
			}
			a, b := eq.X, eq.Y
			if enumIdent(enumOperand(b)) == item {
				a, b = b, a
			}
			other := enumIdent(enumOperand(b))
			if enumIdent(enumOperand(a)) == item && other != item && other != key && isValue(b) && enumError(body[i+1:], response) {
				return listOf(x.X)
			}
		case *ast.IfStmt:
			if x.Init != nil || x.Else != nil {
				return nil
			}
			if enumReturns(x.Body) && enumGuard(x.Cond, receiver) {
				continue
			}
			cond, negated := ast.Unparen(x.Cond), false
			if not, ok := cond.(*ast.UnaryExpr); ok && not.Op == token.NOT {
				cond, negated = not.X, true
			}
			_, name, args := enumCall(cond)
			if name != "Contains" || len(args) != 2 {
				return nil
			}
			list, value := args[0], args[1]
			if isValue(list) {
				list, value = value, list
			}
			if isValue(value) && (negated && enumError(x.Body.List, response) || !negated && enumReturns(x.Body) && enumError(body[i+1:], response)) {
				return listOf(list)
			}
		}
		return nil
	}
	return nil
}

func enumCall(e ast.Expr) (base ast.Expr, name string, args []ast.Expr) {
	if call, ok := ast.Unparen(e).(*ast.CallExpr); ok {
		fun, _ := typeArgument(ast.Unparen(call.Fun))
		if sel, ok := fun.(*ast.SelectorExpr); ok {
			return ast.Unparen(sel.X), sel.Sel.Name, call.Args
		}
		return nil, enumIdent(fun), call.Args
	}
	return nil, "", nil
}

func enumIdent(e ast.Expr) string {
	if id, ok := ast.Unparen(e).(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func enumOperand(e ast.Expr) ast.Expr {
	if base, name, args := enumCall(e); base == nil && name == "string" && len(args) == 1 {
		return ast.Unparen(args[0])
	}
	return ast.Unparen(e)
}

func enumReturns(body *ast.BlockStmt) bool {
	if len(body.List) != 1 {
		return false
	}
	_, ok := body.List[0].(*ast.ReturnStmt)
	return ok
}

func enumGuard(e ast.Expr, receiver string) bool {
	if b, ok := ast.Unparen(e).(*ast.BinaryExpr); ok && b.Op == token.LOR {
		return enumGuard(b.X, receiver) && enumGuard(b.Y, receiver)
	}
	base, name, args := enumCall(e)
	return (name == "IsNull" || name == "IsUnknown") && len(args) == 0 && enumIdent(base) == receiver
}

func enumError(body []ast.Stmt, response string) bool {
	for _, stmt := range body {
		switch x := stmt.(type) {
		case *ast.AssignStmt, *ast.DeclStmt:
			continue
		case *ast.ExprStmt:
			base, name, args := enumCall(x.X)
			diags, ok := base.(*ast.SelectorExpr)
			if !ok || diags.Sel.Name != "Diagnostics" || enumIdent(diags.X) != response {
				continue
			}
			if strings.HasPrefix(name, "Add") && !strings.Contains(name, "Warning") || name == "Append" && slices.ContainsFunc(args, func(arg ast.Expr) bool {
				_, constructor, _ := enumCall(arg)
				return !strings.Contains(constructor, "Warning")
			}) {
				return true
			}
		default:
			return false
		}
	}
	return false
}

// returnedType names X in a function whose body is return X[T]{}.
func returnedType(d *ast.FuncDecl) string {
	if d == nil || d.Body == nil || len(d.Body.List) != 1 {
		return ""
	}
	if ret, ok := d.Body.List[0].(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
		if x, ok := ret.Results[0].(*ast.CompositeLit); ok {
			return typeName(x.Type)
		}
	}
	return ""
}

// typeName returns X for X, *X and X[T].
func typeName(e ast.Expr) string {
	if x, ok := e.(*ast.StarExpr); ok {
		e = x.X
	}
	e, _ = typeArgument(e)
	if x, ok := e.(*ast.Ident); ok {
		return x.Name
	}
	return ""
}

// enumValidator reports whether a generic helper of the provider checks
// membership in the values of its type argument: somewhere on the way it calls
// StringInSlice(F[T](), ...) or OneOf(F[T]()...). fold is set unless a false literal rules out
// that it ignores case.
func (s *reader) enumValidator(f *goFunc, depth int) (found, fold bool) {
	if f == nil || f.decl.Body == nil || f.decl.Type.TypeParams == nil || depth > 4 {
		return false, true
	}
	strict := false
	fold = true
	ast.Inspect(f.decl.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && len(call.Args) == 2 {
			if alias, ok := sel.X.(*ast.Ident); ok && f.file.imports[alias.Name] == validationPackage && sel.Sel.Name == "StringInSlice" {
				if list, ok := call.Args[0].(*ast.CallExpr); ok && len(list.Args) == 0 {
					_, typ := typeArgument(list.Fun)
					found = found || typ != nil
					name, ok := call.Args[1].(*ast.Ident)
					strict = strict || typ != nil && ok && name.Name == "false"
				}
			}
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && len(call.Args) == 1 && call.Ellipsis != token.NoPos {
			if alias, ok := sel.X.(*ast.Ident); ok && f.file.imports[alias.Name] == frameworkHelpers+"stringvalidator" && strings.HasPrefix(sel.Sel.Name, "OneOf") {
				if list, ok := call.Args[0].(*ast.CallExpr); ok && len(list.Args) == 0 {
					_, typ := typeArgument(list.Fun)
					found = found || typ != nil
					strict = strict || typ != nil && sel.Sel.Name == "OneOf"
				}
			}
		}
		if fun, typ := typeArgument(call.Fun); typ != nil {
			if inner := s.callee(f.file, &ast.CallExpr{Fun: fun}); inner != nil && inner != f {
				if ok, innerFold := s.enumValidator(inner, depth+1); ok {
					found = true
					strict = strict || !innerFold
				}
			}
			for _, a := range call.Args {
				if name, ok := a.(*ast.Ident); ok && name.Name == "false" {
					strict = true
				}
			}
		}
		return true
	})
	return found, !strict
}

func returnsStrings(f *goFunc) bool {
	if f == nil || f.decl.Type.Results == nil || len(f.decl.Type.Results.List) != 1 {
		return false
	}
	list, ok := f.decl.Type.Results.List[0].Type.(*ast.ArrayType)
	if !ok || list.Len != nil {
		return false
	}
	name, ok := list.Elt.(*ast.Ident)
	return ok && name.Name == "string"
}
