// Package source learns from the Go source of a provider what its schema does
// not say: which arguments replace a resource, their defaults and the values
// that they accept. It parses the source and never builds or runs it.
package source

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json/jsontext"
	"errors"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"math"
	"path"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/mod/module"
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
	maxArchive = 512 << 20
	maxTotal   = 2 << 30
	maxFile    = 8 << 20
)

var errUnreadable = errors.New("cannot read the provider's source")

// Limit restricts the value of an argument or the count of a nested block.
type Limit struct {
	Kind       string   `json:"kind"`
	Min        int64    `json:"min,omitempty"`
	Max        int64    `json:"max,omitempty"`
	Pattern    string   `json:"pattern,omitempty"`
	Fields     []string `json:"fields,omitempty"`
	Values     []string `json:"values,omitempty"`
	IgnoreCase bool     `json:"ignore_case,omitempty"`
	Optional   bool     `json:"optional,omitempty"` // A block count of zero is allowed even with a positive minimum.
	Each       bool     `json:"each,omitempty"`     // It applies to the elements of a list, set or map.
	Object     bool     `json:"object,omitempty"`   // The subject is one object; Fields names its children.
}

type goPackage struct {
	files      []*goFile
	dataTypes  map[string]bool // Data sources named at run time.
	consts     map[string]string
	computed   map[string]literalValue   // Other constants, by what they are made of.
	values     map[string][]literalValue // Of string enumerations, by type.
	vars       map[string]literalValue
	declared   map[string]declaration // Variables.
	funcs      map[string]*goFunc
	methods    map[string]*ast.FuncDecl  // By type and name, such as T.Values.
	origin     map[*ast.FuncDecl]*goFile // Of methods.
	former     map[string]bool           // Functions that describe the schema of an old state.
	mentions   map[string]bool           // Resource types named in the package.
	candidates []schemaLiteral
	// adjusts holds the types of files that assign Default or ForceNew.
	adjusts map[string]map[string]bool
	planned []plannedResult
	// replaced names the arguments that a function changes in a schema.
	replaced []plannedResult
}

type declaration struct {
	file *goFile
	spec *ast.ValueSpec
}

// plannedResult is the name in a call diff.SetNew(name, value).
type plannedResult struct {
	file *goFile
	name ast.Expr
}

type goFile struct {
	dir, name string
	syntax    *ast.File
	imports   map[string]string
	mentions  map[string]bool
	builds    map[string]bool    // Types that the file names at run time.
	locals    map[string]bool    // Names that some function declares.
	closures  map[string]*goFunc // Of such names, those with one value, a function without parameters.
}

type goFunc struct {
	decl *ast.FuncDecl
	file *goFile
	refs []*goFunc               // Cached by references.
	vars map[*ast.ValueSpec]bool // Cached by variables.
}

type schemaLiteral struct {
	file   *goFile
	fn     *goFunc // That contains it, unless it is a method or a variable.
	fields map[string]argument
	vars   *ast.GenDecl // That contains it.
}

type argument struct {
	fact   verdict
	unread bool   // Some provider configuration validation was not read.
	shape  string // Known kind of a provider configuration argument, for mux agreement.
	// value is the JSON form of a literal default, "" without a default and
	// unknownDefault if the source computes it.
	value string
	// nested holds the fields of a block, by path below it.
	nested        map[string]argument
	limits        []Limit
	groups        []argumentGroup
	singleSDKList bool
	integer       bool
}

const unknownDefault = "?"

// Facts is what the source says about a resource type or provider configuration.
type Facts struct {
	Replace  []string           `json:"replace,omitempty"`
	Defaults map[string]string  `json:"defaults,omitempty"` // Every argument whose default is certain.
	Limits   map[string][]Limit `json:"limits,omitempty"`
	Planned  []string           `json:"planned,omitempty"`  // Results that the provider can set in the plan.
	ID       string             `json:"id,omitempty"`       // The pattern of the resource's ID.
	Integers []string           `json:"integers,omitempty"` // Arguments without a fraction, which the schema calls numbers.
	Config   bool               `json:"config,omitempty"`   // The provider configuration schema was identified.
	Unread   []string           `json:"unread,omitempty"`   // Configuration paths with unread validation.
}

type verdict int

const (
	noField verdict = iota
	keepsResource
	replacesResource
	undecided
	outputField // Set by the provider alone.
)

type reader struct {
	module   string
	packages map[string]*goPackage
	// registered holds the functions that a provider lists for a type, as in
	// "x_queue": resourceQueue().
	registered map[string][]literalValue
	// injected holds arguments that most types have. A provider can add them to
	// its schemas at run time, such as region or id.
	injected map[string]bool
}

// builtType is how the framework names a type: resp.TypeName =
// req.ProviderTypeName + "_queue".
var builtType = regexp.MustCompile(`\bTypeName\s*=\s*\w+\.ProviderTypeName\s*\+\s*"(_[a-z0-9_]+)"`)

var quotedType = regexp.MustCompile(`"([a-z][a-z0-9]*_[a-z0-9_]+)"`)

// Read reads a gzipped source tree. The arguments maps each
// resource type (or Configuration) to the arguments a configuration can set.
// Lists of values can come from its dependencies, which fetch reads if it is
// set. partial tells that some of those are missing.
func Read(ctx context.Context, archive io.Reader, arguments map[string][]string, fetch Fetch) (facts map[string]Facts, partial bool, err error) {
	z, err := gzip.NewReader(io.LimitReader(archive, maxArchive))
	if err != nil {
		return nil, false, errUnreadable
	}
	src := &reader{packages: map[string]*goPackage{}, registered: map[string][]literalValue{}}
	var required []module.Version
	var files []*goFile
	var mu sync.Mutex
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, runtime.GOMAXPROCS(0))
	set := token.NewFileSet()
	bySuffix := map[string][]string{}
	for typ := range arguments {
		name := strings.TrimPrefix(typ, "data.")
		if at := strings.IndexByte(name, '_'); at > 0 && !slices.Contains(bySuffix[name[at:]], name) {
			bySuffix[name[at:]] = append(bySuffix[name[at:]], name)
		}
	}
	parse := func(name string, text []byte) *goFile {
		f, err := parser.ParseFile(set, name, text, parser.SkipObjectResolution)
		if err != nil {
			return nil
		}
		file := &goFile{dir: path.Dir(name), name: name, syntax: f, imports: map[string]string{}, mentions: map[string]bool{}, builds: map[string]bool{}, locals: localNames(f)}
		file.closures = localFunctions(file)
		for _, i := range f.Imports {
			target, _ := strconv.Unquote(i.Path.Value)
			alias := path.Base(target)
			if i.Name != nil {
				alias = i.Name.Name
			}
			file.imports[alias] = target
		}
		for _, m := range quotedType.FindAllSubmatch(text, -1) {
			if arguments[string(m[1])] != nil || arguments["data."+string(m[1])] != nil {
				file.mentions[string(m[1])] = true
			}
		}
		for _, m := range builtType.FindAllSubmatch(text, -1) {
			for _, name := range bySuffix[string(m[1])] {
				file.mentions[name], file.builds[name] = true, true
			}
		}
		return file
	}
	total := int64(0)
	for r := tar.NewReader(z); ; {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || ctx.Err() != nil {
			return nil, false, errUnreadable
		}
		if total += h.Size; total > maxTotal {
			return nil, false, errUnreadable
		}
		_, name, _ := strings.Cut(path.Clean(h.Name), "/") // Below the archive's own directory.
		if h.Typeflag != tar.TypeReg || h.Size > maxFile || name != "go.mod" && (!strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go")) {
			continue
		}
		text, err := io.ReadAll(r)
		if err != nil {
			return nil, false, errUnreadable
		}
		if name == "go.mod" {
			src.module, required = requirements(text)
			continue
		}
		if strings.HasPrefix(name, "vendor/") && !bytes.Contains(text, []byte("ForceNew")) {
			continue // Helpers that return a field are the only use of a dependency.
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			file := parse(name, text)
			if file == nil {
				return
			}
			mu.Lock()
			files = append(files, file)
			mu.Unlock()
		})
	}
	wg.Wait()
	slices.SortFunc(files, func(a, b *goFile) int { return strings.Compare(a.name, b.name) })
	for _, f := range files {
		src.declare(f)
	}
	if fetch != nil {
		partial = !src.loadValues(ctx, files, required, fetch, parse)
	}
	for _, f := range files {
		if ctx.Err() != nil {
			return nil, false, errUnreadable
		}
		if !strings.HasPrefix(f.name, "vendor/") {
			src.collect(f)
		}
	}
	resources := maps.Clone(arguments)
	delete(resources, Configuration)
	src.injected = injectedArguments(resources)
	out := map[string]Facts{}
	if names, ok := arguments[Configuration]; ok {
		if found := src.configuration(files, names); found.Config {
			out[Configuration] = found
		}
	}
	for typ, names := range resources {
		if found := src.facts(typ, names); len(found.Replace)+len(found.Defaults)+len(found.Limits)+len(found.Planned) > 0 {
			out[typ] = found
		}
	}
	return out, partial, nil
}

func (s *reader) declare(f *goFile) {
	p := s.packages[f.dir]
	if p == nil {
		p = &goPackage{consts: map[string]string{}, computed: map[string]literalValue{}, values: map[string][]literalValue{}, funcs: map[string]*goFunc{}, methods: map[string]*ast.FuncDecl{}, origin: map[*ast.FuncDecl]*goFile{}, former: map[string]bool{}, dataTypes: map[string]bool{}, mentions: map[string]bool{}, vars: map[string]literalValue{}, declared: map[string]declaration{}, adjusts: map[string]map[string]bool{"Default": {}, "ForceNew": {}, "ValidateFunc": {}, "ValidateDiagFunc": {}, "ConflictsWith": {}, "ExactlyOneOf": {}, "AtLeastOneOf": {}, "RequiredWith": {}}}
		s.packages[f.dir] = p
	}
	p.files = append(p.files, f)
	maps.Copy(p.mentions, f.mentions)
	maps.Copy(p.former, formerSchemas(f.syntax))
	if strings.Contains(path.Base(f.name), "data_source") {
		maps.Copy(p.dataTypes, f.builds)
	}
	ast.Inspect(f.syntax, func(n ast.Node) bool {
		if kv, ok := n.(*ast.KeyValueExpr); ok {
			if key, ok := kv.Key.(*ast.BasicLit); ok && key.Kind == token.STRING {
				if typ, _ := strconv.Unquote(key.Value); f.mentions[typ] {
					s.registered[typ] = append(s.registered[typ], literalValue{kv.Value, scope{file: f}})
				}
			}
		}
		if lit, ok := n.(*ast.CompositeLit); ok {
			s.register(f, lit)
		}
		if call, ok := n.(*ast.CallExpr); ok && len(call.Args) == 2 {
			if x, ok := call.Fun.(*ast.SelectorExpr); ok && x.Sel.Name == "SetNew" {
				p.planned = append(p.planned, plannedResult{f, call.Args[0]})
			}
		}
		if a, ok := n.(*ast.AssignStmt); ok {
			for i, left := range a.Lhs {
				if name := replacedArgument(a, i); name != nil {
					p.replaced = append(p.replaced, plannedResult{f, name})
					if literalKey(name) {
						continue
					}
				}
				if x, ok := left.(*ast.SelectorExpr); ok && p.adjusts[x.Sel.Name] != nil {
					for typ := range f.mentions {
						if strings.Contains(path.Base(f.name), "data_source") {
							typ = "data." + typ // The resource of that name keeps its own.
						}
						p.adjusts[x.Sel.Name][typ] = true
					}
				}
			}
		}
		return true
	})
	for _, d := range f.syntax.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				p.funcs[d.Name.Name] = &goFunc{decl: d, file: f}
			} else if len(d.Recv.List) == 1 {
				p.methods[typeName(d.Recv.List[0].Type)+"."+d.Name.Name] = d
				p.origin[d] = f
				if typ, values := listedValues(d); typ != "" {
					p.values[typ] = nil
					for _, e := range values {
						p.values[typ] = append(p.values[typ], literalValue{e, scope{file: f}})
					}
				}
			}
		case *ast.GenDecl:
			if d.Tok == token.VAR {
				for _, spec := range d.Specs {
					v := spec.(*ast.ValueSpec)
					for _, name := range v.Names {
						p.declared[name.Name] = declaration{f, v}
					}
					for i := 0; i < len(v.Names) && i < len(v.Values); i++ {
						p.vars[v.Names[i].Name] = literalValue{v.Values[i], scope{file: f}}
					}
				}
			}
			if d.Tok != token.CONST {
				continue
			}
			for _, spec := range d.Specs {
				v, ok := spec.(*ast.ValueSpec)
				for i := 0; ok && i < len(v.Names) && i < len(v.Values); i++ {
					if lit, ok := v.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						p.consts[v.Names[i].Name], _ = strconv.Unquote(lit.Value)
					} else {
						p.computed[v.Names[i].Name] = literalValue{v.Values[i], scope{file: f}}
					}
				}
			}
		}
	}
}

func (s *reader) imported(f *goFile, alias string) *goPackage {
	target := f.imports[alias]
	if p := s.packages[strings.TrimPrefix(target, s.module+"/")]; p != nil {
		return p
	}
	return s.packages["vendor/"+target]
}

// collect records the outermost schema literals of a file.
func (s *reader) collect(f *goFile) {
	p := s.packages[f.dir]
	for _, d := range f.syntax.Decls {
		var fn *goFunc
		if d, ok := d.(*ast.FuncDecl); ok && d.Recv == nil {
			if p.former[d.Name.Name] {
				continue
			}
			fn = p.funcs[d.Name.Name]
		}
		s.collectFrom(f, fn, d)
	}
}

func (s *reader) collectFrom(f *goFile, fn *goFunc, d ast.Decl) {
	vars, _ := d.(*ast.GenDecl)
	ast.Inspect(d, func(n ast.Node) bool {
		if formerSchema(n) != nil {
			return false
		}
		x, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		elements := x.Elts
		if _, isMap := x.Type.(*ast.MapType); !isMap {
			elements = schemaParts(x)
		}
		if len(elements) == 0 {
			return true
		}
		fields := s.schemaFields(f, elements)
		if fields == nil {
			return true
		}
		s.packages[f.dir].candidates = append(s.packages[f.dir].candidates, schemaLiteral{f, fn, fields, vars})
		return false
	})
}

func injectedArguments(arguments map[string][]string) map[string]bool {
	count := map[string]int{}
	for _, names := range arguments {
		for _, name := range names {
			count[name]++
		}
	}
	out := map[string]bool{}
	for name, n := range count {
		if len(arguments) >= 20 && n*10 > len(arguments)*6 {
			out[name] = true
		}
	}
	return out
}

// localFunctions finds build := func() *schema.Schema { ... }, by which a schema
// uses the same argument twice.
func localFunctions(f *goFile) map[string]*goFunc {
	out, seen := map[string]*goFunc{}, map[string]bool{}
	ast.Inspect(f.syntax, func(n ast.Node) bool {
		a, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for i, left := range a.Lhs {
			name := keyName(left)
			if name == "" {
				continue
			}
			delete(out, name)
			if !seen[name] && len(a.Lhs) == len(a.Rhs) {
				if lit, ok := a.Rhs[i].(*ast.FuncLit); ok && len(lit.Type.Params.List) == 0 {
					out[name] = &goFunc{decl: &ast.FuncDecl{Name: ast.NewIdent(name), Type: lit.Type, Body: lit.Body}, file: f}
				}
			}
			seen[name] = true
		}
		return true
	})
	return out
}

// schemaFields reads the elements of a map of arguments, or returns nil if they
// are something else.
func (s *reader) schemaFields(f *goFile, elements []ast.Expr) map[string]argument {
	fields, outputs := map[string]argument{}, 0
	for _, e := range elements {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			return nil
		}
		got := s.field(scope{file: f}, kv.Value, 0, false, false)
		if got.fact == outputField {
			outputs++
		} else if name := s.name(f, kv.Key); got.fact != noField && name != "" {
			fields[name] = got
		}
	}
	if len(fields) == 0 || 2*(len(fields)+outputs) < len(elements) {
		return nil
	}
	return fields
}

// register reads {Name: "x_queue", Schema: resourceQueue()}, whatever the names
// of the two are. Only functions that return a resource count later.
func (s *reader) register(f *goFile, x *ast.CompositeLit) {
	typ := ""
	for _, e := range x.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			if _, named := kv.Key.(*ast.Ident); !named {
				return
			}
			if lit, ok := kv.Value.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if text, _ := strconv.Unquote(lit.Value); f.mentions[text] {
					typ = text
				}
			}
		}
	}
	if typ == "" {
		return
	}
	for _, e := range x.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			switch kv.Value.(type) {
			case *ast.CallExpr, *ast.Ident, *ast.SelectorExpr:
				s.registered[typ] = append(s.registered[typ], literalValue{kv.Value, scope{file: f}})
			}
		}
	}
}

func keyName(e ast.Expr) string {
	if x, ok := e.(*ast.Ident); ok {
		return x.Name
	}
	return ""
}

// assembled joins the maps that a registered function merges into its schema:
// resource(parent) with Schema: merge(base, parent). Each part has to be a
// variable or an argument of the registration.
func (s *reader) assembled(typ string) (out []schemaLiteral) {
	for _, v := range s.registered[typ] {
		call, ok := v.expr.(*ast.CallExpr)
		if !ok {
			continue
		}
		f := s.callee(v.in.file, call)
		for range 3 { // func projectMember() *schema.Resource { return member(parent) }
			if f == nil || f.decl.Body == nil || len(f.decl.Body.List) != 1 || len(call.Args) != 0 {
				break
			}
			ret, ok := f.decl.Body.List[0].(*ast.ReturnStmt)
			if !ok || len(ret.Results) != 1 {
				break
			}
			next, ok := ret.Results[0].(*ast.CallExpr)
			if !ok {
				break
			}
			call, v.in = next, scope{file: f.file}
			f = s.callee(f.file, call)
		}
		if f == nil || f.decl.Body == nil {
			continue
		}
		passed := map[string]literalValue{}
		i := 0
		for _, field := range f.decl.Type.Params.List {
			for _, name := range field.Names {
				if i < len(call.Args) {
					passed[name.Name] = literalValue{call.Args[i], v.in}
				}
				i++
			}
		}
		var merge *ast.CallExpr
		ast.Inspect(f.decl.Body, func(n ast.Node) bool {
			if kv, ok := n.(*ast.KeyValueExpr); ok && keyName(kv.Key) == "Schema" && merge == nil {
				merge, _ = kv.Value.(*ast.CallExpr)
			}
			return merge == nil
		})
		if merge == nil || len(merge.Args) < 2 {
			continue
		}
		fields := map[string]argument{}
		for _, part := range merge.Args {
			value := literalValue{part, scope{file: f.file}}
			if arg, ok := passed[keyName(part)]; ok {
				value = arg
			}
			for range 3 {
				if next, ok := s.variable(value.in, value.expr); ok {
					value = next
				}
			}
			lit, ok := value.expr.(*ast.CompositeLit)
			if !ok {
				fields = nil
				break
			}
			if len(lit.Elts) == 0 {
				continue
			}
			found := s.schemaFields(value.in.file, lit.Elts)
			if found == nil {
				fields = nil
				break
			}
			maps.Copy(fields, found)
		}
		if len(fields) > 0 {
			out = append(out, schemaLiteral{v.in.file, f, fields, nil})
		}
	}
	return out
}

// implementations returns all functions that the ones registered for a type
// refer to, or nil without such a registration. Providers keep the code of
// resources that they have replaced, and it looks the same.
func (s *reader) implementations(typ string) map[*goFunc]bool {
	var out map[*goFunc]bool
	var next []*goFunc
	for _, v := range s.registered[typ] {
		e := v.expr
		if call, ok := e.(*ast.CallExpr); ok {
			e = call.Fun
		}
		f := s.callee(v.in.file, &ast.CallExpr{Fun: e})
		if f == nil || f.decl.Type.Results == nil || len(f.decl.Type.Results.List) != 1 {
			continue
		}
		result := f.decl.Type.Results.List[0].Type
		if x, ok := result.(*ast.StarExpr); ok {
			result = x.X
		}
		if sel, ok := result.(*ast.SelectorExpr); !ok || sel.Sel.Name != "Resource" {
			continue // Such as a table of converters.
		}
		if out == nil {
			out = map[*goFunc]bool{}
		}
		out[f] = true
		next = append(next, f)
	}
	for depth := 0; depth < 6 && len(next) > 0; depth++ {
		var found []*goFunc
		for _, f := range next {
			for _, g := range s.references(f) {
				if !out[g] {
					out[g] = true
					found = append(found, g)
				}
			}
		}
		next = found
	}
	return out
}

// references lists the functions of the provider that a function mentions.
func (s *reader) references(f *goFunc) []*goFunc {
	if f.refs != nil || f.decl.Body == nil {
		return f.refs
	}
	f.refs = []*goFunc{}
	ast.Inspect(f.decl.Body, func(n ast.Node) bool {
		if e, ok := n.(ast.Expr); ok {
			switch e.(type) {
			case *ast.Ident, *ast.SelectorExpr:
				if g := s.callee(f.file, &ast.CallExpr{Fun: e}); g != nil {
					f.refs = append(f.refs, g)
				}
			}
		}
		return true
	})
	return f.refs
}

// variables returns the variables of packages that functions refer to, also
// through the values of others.
func (s *reader) variables(from map[*goFunc]bool) map[*ast.ValueSpec]bool {
	out := map[*ast.ValueSpec]bool{}
	var follow func(f *goFile, n ast.Node, found map[*ast.ValueSpec]bool)
	follow = func(f *goFile, n ast.Node, found map[*ast.ValueSpec]bool) {
		ast.Inspect(n, func(n ast.Node) bool {
			p, name := s.packages[f.dir], ""
			switch x := n.(type) {
			case *ast.Ident:
				name = x.Name
			case *ast.SelectorExpr:
				if alias, ok := x.X.(*ast.Ident); ok {
					if other := s.imported(f, alias.Name); other != nil {
						p, name = other, x.Sel.Name
					}
				}
			}
			if v := p.declared[name]; v.spec != nil && !found[v.spec] {
				found[v.spec] = true
				follow(v.file, v.spec, found)
			}
			return true
		})
	}
	for f := range from {
		if f.vars == nil {
			f.vars = map[*ast.ValueSpec]bool{}
			if f.decl.Body != nil {
				follow(f.file, f.decl.Body, f.vars)
			}
		}
		maps.Copy(out, f.vars)
	}
	return out
}

// formerSchema returns the schema from which a provider upgrades or moves a state.
func formerSchema(n ast.Node) ast.Expr {
	if kv, ok := n.(*ast.KeyValueExpr); ok {
		if key, ok := kv.Key.(*ast.Ident); ok && (key.Name == "PriorSchema" || key.Name == "SourceSchema") {
			return kv.Value
		}
	}
	return nil
}

// formerSchemas names the functions that build such schemas, directly or for
// a variable. Other names do no harm.
func formerSchemas(f *ast.File) map[string]bool {
	out := map[string]bool{}
	names := func(n ast.Node) {
		ast.Inspect(n, func(n ast.Node) bool {
			if x, ok := n.(*ast.Ident); ok {
				out[x.Name] = true
			}
			return true
		})
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if v := formerSchema(n); v != nil {
			names(v)
		}
		return true
	})
	if len(out) == 0 {
		return out
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if a, ok := n.(*ast.AssignStmt); ok && len(a.Lhs) == 1 && len(a.Rhs) == 1 {
			left, ok := a.Lhs[0].(*ast.Ident)
			if call, isCall := a.Rhs[0].(*ast.CallExpr); ok && isCall && out[left.Name] {
				names(call.Fun)
			}
		}
		return true
	})
	return out
}

// literalKey reports whether a key is written out. Another may be any argument.
func literalKey(e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.BasicLit:
		return true
	case *ast.SelectorExpr: // A constant, such as names.AttrKind.
		_, ok := x.X.(*ast.Ident)
		return ok
	}
	return false
}

// replacedArgument returns the key in schema["name"] = &schema.Schema{...} and
// schema["name"].ValidateFunc = f. Providers do so for the time of a transition.
func replacedArgument(a *ast.AssignStmt, i int) ast.Expr {
	left := a.Lhs[i]
	sel, field := left.(*ast.SelectorExpr)
	if field {
		if sel.Sel.Name != "ValidateFunc" && sel.Sel.Name != "ValidateDiagFunc" {
			return nil
		}
		left = sel.X
	}
	index, ok := left.(*ast.IndexExpr)
	if !ok || !field && len(a.Lhs) != len(a.Rhs) {
		return nil
	}
	if !field {
		value := a.Rhs[i]
		if u, ok := value.(*ast.UnaryExpr); ok {
			value = u.X
		}
		lit, ok := value.(*ast.CompositeLit)
		if !ok {
			return nil
		}
		if t, ok := lit.Type.(*ast.SelectorExpr); !ok || t.Sel.Name != "Schema" {
			return nil
		}
	}
	return index.Index
}

// schemaParts joins the two maps of schema.Schema{Attributes: ..., Blocks: ...},
// the form of the framework. Each alone may not resemble the resource type.
func schemaParts(x *ast.CompositeLit) (out []ast.Expr) {
	if sel, ok := x.Type.(*ast.SelectorExpr); !ok || sel.Sel.Name != "Schema" {
		return nil
	}
	for _, e := range x.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			return nil
		}
		if key, ok := kv.Key.(*ast.Ident); ok && (key.Name == "Attributes" || key.Name == "Blocks") {
			part, ok := kv.Value.(*ast.CompositeLit)
			if !ok {
				return nil
			}
			out = append(out, part.Elts...)
		}
	}
	return out
}

func (s *reader) name(f *goFile, e ast.Expr) string {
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

func (s *reader) field(sc scope, e ast.Expr, depth int, nested, config bool) argument {
	f := sc.file
	if u, ok := e.(*ast.UnaryExpr); ok {
		e = u.X
	}
	switch x := e.(type) {
	case *ast.CompositeLit:
		return s.literalField(sc, x, depth, nested, config)
	case *ast.Ident:
		if config {
			if v := s.configExpression(sc, x, depth); v.expr != x {
				return s.field(v.in, v.expr, depth+1, nested, config)
			}
		}
	case *ast.CallExpr:
		callee := s.callee(f, x)
		if closure := f.closures[keyName(x.Fun)]; closure != nil && len(x.Args) == 0 {
			callee = closure
		}
		if callee == nil && len(x.Args) == 0 {
			callee = s.onceValue(sc, x.Fun)
		}
		unclear := argument{fact: undecided, value: unknownDefault, unread: config}
		if callee == nil || callee.decl.Body == nil || depth > 4 {
			return unclear
		}
		found := argument{}
		inner := scope{file: callee.file, params: s.bind(callee, x.Args, sc)}
		ast.Inspect(callee.decl.Body, func(n ast.Node) bool {
			if _, nested := n.(*ast.FuncLit); nested {
				return false
			}
			if ret, ok := n.(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
				got := s.field(inner, ret.Results[0], depth+1, nested, config)
				if config && got.fact == noField {
					got = unclear
				}
				if found.fact == noField {
					found = got
				} else if config {
					found.unread = found.unread || got.unread || !reflect.DeepEqual(found.nested, got.nested)
					found.unread = found.unread || !reflect.DeepEqual(found.limits, got.limits) || !reflect.DeepEqual(found.groups, got.groups)
					if !sameConfigShape(found, got) {
						found.shape = ""
						found.unread = true
						found.nested, found.limits, found.groups = nil, nil, nil
					}
					found.nested = commonFields(found.nested, got.nested)
					found.agreeLimits(got)
					found.integer = found.integer && got.integer
				} else {
					if found.fact != got.fact {
						found.fact = undecided
					}
					if found.value != got.value {
						found.value = unknownDefault
					}
					found.nested, found.limits, found.groups = nil, nil, nil // The alternatives may differ inside.
					found.singleSDKList = false
					found.integer = found.integer && got.integer
				}
			}
			return true
		})
		if found.fact == noField {
			return unclear
		}
		return found
	}
	return argument{}
}

// bind gives the parameters of a function the arguments of a call.
func (s *reader) bind(f *goFunc, args []ast.Expr, sc scope) map[string]literalValue {
	out := map[string]literalValue{}
	i := 0
	for _, field := range f.decl.Type.Params.List {
		if _, variadic := field.Type.(*ast.Ellipsis); variadic {
			break
		}
		for _, name := range field.Names {
			if i < len(args) {
				out[name.Name] = literalValue{args[i], sc}
			}
			i++
		}
	}
	return out
}

// onceValue returns the function in a variable such as
// var Policy = sync.OnceValue(policySchema) or sync.OnceValue(policySchema(x)).
func (s *reader) onceValue(sc scope, e ast.Expr) *goFunc {
	v, ok := s.variable(sc, e)
	if !ok {
		return nil
	}
	call, ok := v.expr.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return nil
	}
	if sel, ok := call.Fun.(*ast.SelectorExpr); !ok || sel.Sel.Name != "OnceValue" || v.in.file.imports[identName(sel.X)] != "sync" {
		return nil
	}
	literal := func(f *goFile, e ast.Expr) *goFunc {
		if fn, ok := e.(*ast.FuncLit); ok {
			return &goFunc{decl: &ast.FuncDecl{Name: ast.NewIdent(""), Type: fn.Type, Body: fn.Body}, file: f}
		}
		return nil
	}
	if maker, ok := call.Args[0].(*ast.CallExpr); ok {
		f := s.callee(v.in.file, maker)
		if f == nil || f.decl.Body == nil || len(f.decl.Body.List) != 1 {
			return nil
		}
		ret, ok := f.decl.Body.List[0].(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 1 {
			return nil
		}
		return literal(f.file, ret.Results[0])
	}
	if fn := literal(v.in.file, call.Args[0]); fn != nil {
		return fn
	}
	return s.callee(v.in.file, &ast.CallExpr{Fun: call.Args[0]})
}

// defaultValue decodes a literal, a string constant, or a static default of
// the plugin framework such as stringdefault.StaticString("x").
func (s *reader) defaultValue(f *goFile, e ast.Expr) string {
	switch x := e.(type) {
	case *ast.BasicLit:
		switch x.Kind {
		case token.STRING:
			text, err := strconv.Unquote(x.Value)
			if err == nil {
				if quoted, err := jsontext.AppendQuote(nil, text); err == nil {
					return string(quoted)
				}
			}
		case token.INT:
			return constant.MakeFromLiteral(x.Value, x.Kind, 0).ExactString()
		case token.FLOAT:
			if n, _ := constant.Float64Val(constant.ToFloat(constant.MakeFromLiteral(x.Value, x.Kind, 0))); !math.IsInf(n, 0) {
				return strconv.FormatFloat(n, 'f', -1, 64)
			}
		}
	case *ast.UnaryExpr:
		if n := s.defaultValue(f, x.X); x.Op == token.SUB && n != unknownDefault && !strings.HasPrefix(n, "\"") {
			return "-" + n
		}
	case *ast.Ident:
		switch x.Name {
		case "true", "false":
			return x.Name
		case "nil":
			return ""
		}
		if text, ok := s.packages[f.dir].consts[x.Name]; ok {
			return strconv.Quote(text)
		}
	case *ast.SelectorExpr:
		if alias, ok := x.X.(*ast.Ident); ok {
			if p := s.imported(f, alias.Name); p != nil {
				if text, ok := p.consts[x.Sel.Name]; ok {
					return strconv.Quote(text)
				}
			}
		}
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok && len(x.Args) == 1 && strings.HasPrefix(sel.Sel.Name, "Static") {
			return s.defaultValue(f, x.Args[0])
		}
		if name, ok := x.Fun.(*ast.Ident); ok && name.Name == "string" && len(x.Args) == 1 {
			return s.defaultValue(f, x.Args[0])
		}
	}
	return unknownDefault
}

func (s *reader) literalField(sc scope, x *ast.CompositeLit, depth int, inner, config bool) argument {
	f := sc.file
	value := ""
	var unread, validated bool
	var shape string
	validator := sc
	if config {
		validator.unread = &unread
	}
	var nested map[string]argument
	var limits, count, objectLimits, each, elem []Limit
	var groups []argumentGroup
	scalar, integer, converted, sdkList, maxOne := false, false, false, false, false
	items, plain := Limit{Kind: "item_count", Max: math.MaxInt64}, false // Plain elements, not blocks.
	ordered := false                                                     // A list or set of the SDK, which ignores validators of map elements.
	fact, isField, settable, computed := keepsResource, false, false, false
	for _, e := range x.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			return argument{}
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok {
			return argument{}
		}
		if key.Name == "CustomType" {
			if values := s.enumType(sc, kv.Value); values != nil {
				limits = append(limits, Limit{Kind: "enum", Values: values})
			} else if limit, ok := s.formatType(sc, kv.Value); ok {
				limits = append(limits, limit)
			} else {
				converted, unread = true, config
			}
		}
		switch key.Name {
		case "Required", "Optional":
			isField, settable = true, true
		case "Computed":
			isField, computed = true, true
		case "Type", "CustomType", "ElementType":
			isField = true
			if sel, ok := kv.Value.(*ast.SelectorExpr); ok {
				if config && key.Name == "Type" {
					shape = configShape(strings.TrimPrefix(sel.Sel.Name, "Type"))
				}
				ordered = sel.Sel.Name == "TypeList" || sel.Sel.Name == "TypeSet"
				scalar = sel.Sel.Name == "TypeString" || sel.Sel.Name == "TypeInt" || sel.Sel.Name == "TypeFloat"
				sdkList = key.Name == "Type" && sel.Sel.Name == "TypeList"
				integer = sel.Sel.Name == "TypeInt"
			}
		case "MaxItems":
			n, ok := s.integer(sc, kv.Value)
			unread = unread || config && !ok
			maxOne = ok && n == 1
			if ok && n > 0 {
				items.Max = n
			}
		case "MinItems":
			if n, ok := s.integer(sc, kv.Value); ok {
				items.Min = n
			} else {
				unread = unread || config
			}
		case "ValidateFunc", "ValidateDiagFunc":
			if identName(kv.Value) != "nil" {
				validated = true
				limits = s.limits(validator, kv.Value, 0)
			}
		case "Validators":
			if list, ok := kv.Value.(*ast.CompositeLit); ok {
				sel, ok := x.Type.(*ast.SelectorExpr)
				block := ok && strings.HasSuffix(sel.Sel.Name, "NestedBlock")
				for _, v := range list.Elts {
					elements := s.elementLimits(validator, v)
					each = append(each, elements...)
					kind, peers := s.frameworkGroup(f, v, inner, false)
					if kind != "" {
						groups = append(groups, argumentGroup{kind: kind, names: peers})
					}
					if config {
						required, least, most := s.sizes(sc, []ast.Expr{v})
						if len(elements) > 0 || kind != "" || block && required || !required && (least > 0 || most > 0) {
							continue
						}
					}
					validated = true
					limits = append(limits, s.limits(validator, v, 0)...)
				}
				count = s.blockCount(sc, list.Elts)
				if _, lower, upper := s.sizes(sc, list.Elts); lower > 0 || upper > 0 {
					items.Min = lower
					if upper > 0 {
						items.Max = upper
					}
				}
			} else if identName(kv.Value) != "nil" {
				unread = unread || config
			}
		case "ConflictsWith", "ExactlyOneOf", "AtLeastOneOf", "RequiredWith":
			if peers, ok := s.texts(sc, kv.Value, 0); ok {
				groups = append(groups, argumentGroup{kind: key.Name, names: peers, sdk: true})
			} else if identName(kv.Value) != "nil" {
				unread = unread || config
			}
		case "Elem", "NestedObject", "Attributes", "Blocks":
			if depth >= 8 {
				unread = unread || config
			}
			if key.Name == "Elem" && depth < 8 {
				child := s.field(sc, kv.Value, depth+1, true, config)
				elem = child.limits
				unread = unread || child.unread
				e := kv.Value
				if ref, ok := e.(*ast.UnaryExpr); ok {
					e = ref.X
				}
				if lit, ok := e.(*ast.CompositeLit); ok {
					sel, ok := lit.Type.(*ast.SelectorExpr)
					plain = ok && sel.Sel.Name == "Schema"
				}
			}
			isField = isField || key.Name != "Elem"
			if depth < 8 {
				var object *[]Limit
				if key.Name == "NestedObject" {
					object = &objectLimits
				}
				if fields := s.nestedFields(sc, kv.Value, depth+1, object, validator.unread); nested == nil {
					nested = fields
				} else {
					maps.Copy(nested, fields)
				}
			}
		case "Default":
			value = s.defaultValue(f, kv.Value)
		case "DefaultFunc":
			value = unknownDefault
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
		return argument{}
	case computed && !settable:
		return argument{fact: outputField}
	}
	if sel, ok := x.Type.(*ast.SelectorExpr); ok { // The framework has a type of attribute for each.
		if config && f.imports[identName(sel.X)] == frameworkConfig+"/schema" {
			shape = configShape(strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(sel.Sel.Name, "Attribute"), "Block"), "Nested"))
		}
		integer = integer || sel.Sel.Name == "Int64Attribute" || sel.Sel.Name == "Int32Attribute"
		switch sel.Sel.Name {
		case "ListAttribute", "SetAttribute", "ListNestedAttribute", "SetNestedAttribute":
			ordered, plain = true, true
		}
		scalar = scalar || sel.Sel.Name == "StringAttribute" || sel.Sel.Name == "Int64Attribute" || sel.Sel.Name == "Int32Attribute" || sel.Sel.Name == "Float64Attribute"
	}
	if !scalar || converted { // Validators see what a custom type makes of the value.
		unread = unread || config && validated
		limits = nil
	}
	if sel, ok := x.Type.(*ast.SelectorExpr); ok {
		switch sel.Sel.Name {
		case "ListNestedBlock", "SetNestedBlock":
			limits = count
		}
		if converted && (sel.Sel.Name == "SetNestedBlock" || sel.Sel.Name == "SetNestedAttribute") {
			// Relative paths may not match a set element with a custom value type.
			objectLimits = nil
			for path, f := range nested {
				f.groups = nil
				f.limits = slices.DeleteFunc(slices.Clone(f.limits), func(c Limit) bool { return c.Object })
				nested[path] = f
			}
		}
	}
	if ordered && plain && (items.Min > 0 || items.Max < math.MaxInt64) && items.Min <= items.Max {
		limits = append(limits, items)
	}
	if ordered && elem != nil {
		each = elem
	}
	for _, c := range each {
		if c.Kind != "block_count" && !c.Each {
			c.Each = true
			limits = append(limits, c)
		}
	}
	return argument{fact: fact, value: value, nested: nested, limits: append(limits, objectLimits...), groups: groups, singleSDKList: sdkList && maxOne, integer: integer && !converted, unread: unread, shape: shape}
}

// facts picks the literal that describes a type. Several resources of one
// service often look alike, so a file that names the type comes first, and
// candidates of equal rank must agree.
func (s *reader) facts(typ string, names []string) Facts {
	typ, data := strings.CutPrefix(typ, "data.")
	names = slices.Sorted(slices.Values(names)) // The first of a group reports it.
	arguments := make(map[string]bool, len(names))
	for _, name := range names {
		arguments[name] = true
	}
	_, short, _ := strings.Cut(typ, "_")
	type ranked struct {
		schema schemaLiteral
		score  float64
	}
	var all []ranked
	best := 0.0
	// Small providers build type names at run time, so none is written out.
	unnamed := !slices.ContainsFunc(slices.Collect(maps.Values(s.packages)), func(p *goPackage) bool { return p.mentions[typ] })
	registered := s.implementations(typ)
	var used map[*ast.ValueSpec]bool
	if registered != nil {
		used = s.variables(registered)
	}
	for dir, p := range s.packages {
		if len(p.candidates) == 0 || !unnamed && !p.mentions[typ] && !s.mentionedAbove(dir, typ) {
			continue
		}
		for _, c := range p.candidates {
			if registered != nil && (c.fn != nil && !registered[c.fn] || c.fn == nil && !slices.ContainsFunc(slices.Collect(maps.Keys(registered)), func(f *goFunc) bool { return f.file.dir == dir })) {
				continue
			}
			if registered != nil && c.vars != nil && !slices.ContainsFunc(c.vars.Specs, func(x ast.Spec) bool { v, ok := x.(*ast.ValueSpec); return ok && used[v] }) {
				continue
			}
			shared := 0
			for name := range c.fields {
				if arguments[name] {
					shared++
				}
			}
			expected := len(arguments)
			for name := range arguments {
				if _, ok := c.fields[name]; !ok && s.injected[name] {
					expected--
				}
			}
			overlap := float64(shared) / float64(max(expected+len(c.fields)-shared, 1))
			base := path.Base(c.file.name)
			// The schema of a data source is often derived from a resource, and
			// then only its own file says so.
			if data && !c.file.mentions[typ] && base != "data_source_"+typ+".go" && base != "data_source_"+short+".go" && (base != "data_source.go" || path.Base(dir) != short) && (!p.dataTypes[typ] || overlap < 0.9) {
				continue
			}
			named := c.file.mentions[typ] || strings.Contains(c.file.name, short)
			if overlap < 0.5 || unnamed && (overlap < 0.9 || !strings.Contains(base, short)) || !named && overlap < 0.75 || strings.Contains(c.file.name, "migrat") || strings.Contains(base, "data_source") != data {
				continue
			}
			score := float64(shared) / float64(len(arguments)+len(c.fields)-shared)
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
	for _, c := range s.assembled(typ) {
		complete := true
		for name := range c.fields {
			complete = complete && arguments[name]
		}
		for name := range arguments {
			_, ok := c.fields[name]
			complete = complete && (ok || s.injected[name] || name == "id" || name == "timeouts")
		}
		if complete { // It is no guess then.
			all, best = []ranked{{c, 2}}, 2
		}
	}
	out := Facts{Defaults: map[string]string{}}
	for _, name := range names {
		var agreed argument
		known := false
		for _, r := range all {
			if r.score < best-0.05 {
				continue
			}
			got, ok := r.schema.fields[name]
			if !ok {
				got = argument{fact: undecided, value: unknownDefault}
			}
			if !known {
				agreed, known = got, true
				continue
			}
			if agreed.fact != got.fact {
				agreed.fact = undecided
			}
			if agreed.value != got.value {
				agreed.value = unknownDefault
			}
			agreed.integer = agreed.integer && got.integer
			agreed.nested = commonFields(agreed.nested, got.nested)
			agreed.agreeLimits(got)
		}
		if !known {
			continue
		}
		out.add(name, agreed, "", func(peer string) bool { return arguments[peer] })
		for _, path := range slices.Sorted(maps.Keys(agreed.nested)) {
			inner := agreed.nested[path]
			if inner.value == "" {
				inner.value = unknownDefault // Most have none, and that alone is of no use.
			}
			parent := path[:strings.LastIndexByte(path, '.')+1]
			sdkPrefix := noSDKPrefix
			if len(inner.groups) > 0 {
				sdkPrefix = agreed.sdkPrefix(name, strings.TrimSuffix(parent, "."))
			}
			out.add(name+"."+path, inner, sdkPrefix, func(peer string) bool {
				_, ok := agreed.nested[parent+peer]
				return ok
			})
		}
	}
	var related []argumentGroup
	for i, r := range slices.DeleteFunc(all, func(r ranked) bool { return r.score < best-0.05 }) {
		if got := s.configGroups(r.schema.file, data); i == 0 {
			related = got
		} else if !reflect.DeepEqual(got, related) {
			related = nil
			break
		}
	}
	for _, g := range related {
		if slices.ContainsFunc(g.names, func(name string) bool { return !arguments[name] }) {
			continue // The file may have another resource.
		}
		for i, name := range g.names {
			if i == 0 || g.kind == "ConflictsWith" {
				out.addLimits(name, argument{groups: []argumentGroup{g}}, "", func(peer string) bool { return arguments[peer] })
			}
		}
	}
	// Some types take the schema of another and change it in a loop.
	for _, p := range s.packages {
		adjusted := func(field string) bool { return p.adjusts[field][typ] || data && p.adjusts[field]["data."+typ] }
		if adjusted("Default") {
			out.Defaults = map[string]string{}
		}
		if adjusted("ForceNew") {
			out.Replace = nil
		}
		for _, r := range p.planned {
			if name := s.name(r.file, r.name); name != "" && !data && r.file.mentions[typ] && !slices.Contains(out.Planned, name) {
				out.Planned = append(out.Planned, name)
			}
		}
		for name := range p.adjusts {
			if adjusted(name) && name != "Default" && name != "ForceNew" {
				out.Limits = nil
			}
		}
	}
	// The literal is not the last word on an argument that is replaced.
	for _, r := range all {
		if r.score < best-0.05 {
			continue
		}
		for _, x := range s.packages[r.schema.file.dir].replaced {
			if strings.Contains(path.Base(x.file.name), "data_source") != data {
				continue
			}
			if name := s.name(x.file, x.name); name != "" && len(r.schema.fields[name].groups)+len(r.schema.fields[name].limits) > 0 {
				maps.DeleteFunc(out.Limits, func(path string, _ []Limit) bool { return path == name || strings.HasPrefix(path, name+".") })
			}
		}
	}
	if !data {
		out.ID = s.resourceID(typ)
	}
	if data {
		out.Replace, out.Defaults = nil, nil // Nothing is planned for it.
	}
	slices.Sort(out.Replace)
	slices.Sort(out.Integers)
	slices.Sort(out.Planned)
	return out
}

// mentionedAbove covers providers that register a type one or two directories
// above its implementation.
func (s *reader) mentionedAbove(dir, typ string) bool {
	for range 2 {
		dir = path.Dir(dir)
		if p := s.packages[dir]; p != nil && p.mentions[typ] {
			return true
		}
	}
	return false
}

// sdkPrefix returns the path to the only possible SDK instance of an object.
func (f argument) sdkPrefix(root, parent string) string {
	if !f.singleSDKList {
		return noSDKPrefix
	}
	if parent == "" {
		return root + ".0."
	}
	for path := parent; path != ""; {
		if !f.nested[path].singleSDKList {
			return noSDKPrefix
		}
		path = path[:strings.LastIndexByte(path, '.')+1]
		path = strings.TrimSuffix(path, ".")
	}
	return root + ".0." + strings.ReplaceAll(parent, ".", ".0.") + ".0."
}

// nestedFields flattens the fields below a block: the Schema of an SDK
// resource, or the Attributes and Blocks of a nested object.
func (s *reader) nestedFields(sc scope, e ast.Expr, depth int, object *[]Limit, unread *bool) map[string]argument {
	if unread != nil {
		value := s.configExpression(sc, e, depth)
		sc, e = value.in, value.expr
	}
	f := sc.file
	if u, ok := e.(*ast.UnaryExpr); ok {
		e = u.X
	}
	if call, ok := e.(*ast.CallExpr); ok && depth < 8 {
		if callee := s.callee(f, call); callee != nil && callee.decl.Body != nil && len(callee.decl.Body.List) == 1 {
			if ret, ok := callee.decl.Body.List[0].(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
				return s.nestedFields(scope{file: callee.file}, ret.Results[0], depth+1, object, unread)
			}
		}
		return nil
	}
	x, ok := e.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	out := map[string]argument{}
	if _, isMap := x.Type.(*ast.MapType); !isMap {
		var validators []ast.Expr
		for _, e := range x.Elts {
			kv, ok := e.(*ast.KeyValueExpr)
			if !ok {
				return nil
			}
			switch key, ok := kv.Key.(*ast.Ident); {
			case !ok:
			case key.Name == "SchemaFunc":
				if lit, ok := kv.Value.(*ast.FuncLit); ok && len(lit.Body.List) == 1 {
					if ret, ok := lit.Body.List[0].(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
						maps.Copy(out, s.nestedFields(sc, ret.Results[0], depth, nil, unread))
					}
				}
			case key.Name == "Schema" || key.Name == "Attributes" || key.Name == "Blocks":
				fields := s.nestedFields(sc, kv.Value, depth, nil, unread)
				if unread != nil && fields == nil {
					*unread = true
				}
				maps.Copy(out, fields)
			case key.Name == "Validators" && object != nil:
				if list, ok := kv.Value.(*ast.CompositeLit); ok {
					validators = list.Elts
				} else if unread != nil && identName(kv.Value) != "nil" {
					*unread = true
				}
			}
		}
		for _, v := range validators {
			kind, names := s.frameworkGroup(f, v, true, true)
			if peers := groupPeers(names, false, "", func(name string) bool { _, ok := out[name]; return ok }); len(peers) > 0 {
				*object = append(*object, Limit{Kind: groupKinds[kind], Fields: peers, Object: true})
			} else if unread != nil {
				*unread = true
			}
		}
		return out
	}
	for _, e := range x.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			return nil
		}
		name := s.name(f, kv.Key)
		got := s.field(sc, kv.Value, depth, true, unread != nil)
		if unread != nil && (name == "" || got.fact == noField) {
			*unread = true
		}
		if name == "" || got.fact == noField || got.fact == outputField {
			continue
		}
		out[name] = got
		for path, inner := range got.nested {
			out[name+"."+path] = inner
		}
	}
	return out
}

func (s *reader) callee(f *goFile, x *ast.CallExpr) *goFunc {
	switch fun := x.Fun.(type) {
	case *ast.Ident:
		return s.packages[f.dir].funcs[fun.Name]
	case *ast.SelectorExpr:
		if alias, ok := fun.X.(*ast.Ident); ok {
			if p := s.imported(f, alias.Name); p != nil {
				return p.funcs[fun.Sel.Name]
			}
		}
	}
	return nil
}

// agreeLimits keeps limits only if both candidates state the same ones.
func (f *argument) agreeLimits(other argument) {
	if !reflect.DeepEqual(f.limits, other.limits) {
		f.limits = nil
	}
	if !reflect.DeepEqual(f.groups, other.groups) {
		f.groups = nil
	}
	f.singleSDKList = f.singleSDKList && other.singleSDKList
}

func (a *Facts) add(name string, f argument, sdkPrefix string, member func(string) bool) {
	a.addLimits(name, f, sdkPrefix, member)
	if f.integer {
		a.Integers = append(a.Integers, name)
	}
	if f.fact == replacesResource {
		a.Replace = append(a.Replace, name)
	}
	if f.value != unknownDefault {
		a.Defaults[name] = f.value
	}
}

// commonFields keeps what two candidates agree on.
func commonFields(a, b map[string]argument) map[string]argument {
	out := map[string]argument{}
	for path, x := range a {
		y, ok := b[path]
		if !ok {
			continue
		}
		if x.fact != y.fact {
			x.fact = undecided
		}
		if !sameConfigShape(x, y) {
			x.shape, x.unread, x.limits, x.groups = "", true, nil, nil
		}
		if x.value != y.value {
			x.value = unknownDefault
		}
		x.nested = nil
		x.integer = x.integer && y.integer
		x.unread = x.unread || y.unread || !reflect.DeepEqual(x.limits, y.limits) || !reflect.DeepEqual(x.groups, y.groups)
		x.agreeLimits(y)
		out[path] = x
	}
	return out
}
