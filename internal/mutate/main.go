// Command mutate measures what the tests notice. It builds one test binary
// with every mutation of a package in it, and then enables one at a time for
// the tests that reach it.
//
//	go run ./internal/mutate [-by PACKAGE,...] [-file REGEXP] [-all] DIR
//
// It prints each surviving mutation and exits 1 if there are more than -allow.
package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// support is compiled into the package under test. A hit is recorded once, so
// that the baseline run of a test shows which mutations it can notice.
const support = `package %s

import (
	"os"
	"runtime/metrics"
	"strconv"
	"sync/atomic"
	"time"
)

var (
	mutateActive, _ = strconv.Atoi(os.Getenv("TFCK_MUTANT"))
	mutateHits      = os.Getenv("TFCK_MUTANT_HITS")
	mutateSeen      [%d]atomic.Bool
)

// A mutation can loop forever and allocate without end. The test then ends
// itself, also if nobody is left to stop it.
func init() {
	if mutateActive == 0 {
		return
	}
	parent := os.Getppid()
	go func() {
		heap := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
		for range time.Tick(50 * time.Millisecond) {
			metrics.Read(heap)
			if os.Getppid() != parent || heap[0].Value.Uint64() > 1<<30 {
				os.Exit(3)
			}
		}
	}()
}

func mutateOn(id int) bool {
	if mutateHits != "" && !mutateSeen[id].Swap(true) {
		f, err := os.OpenFile(mutateHits, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			panic(err)
		}
		_, _ = f.WriteString(strconv.Itoa(id) + "\n")
		_ = f.Close()
	}
	return mutateActive == id
}

func mutateNot(id int, v bool) bool { return v != mutateOn(id) }

func mutateOther(id int, v, other bool) bool {
	if mutateOn(id) {
		return other
	}
	return v
}
`

type mutant struct{ where, what string }

type suite struct {
	dir, binary string
	tests       []string
}

type testRun struct {
	suite int
	name  string
	took  time.Duration
}

var mutants = []mutant{{}} // The first ID is 1.

func main() {
	by := flag.String("by", "", "comma-separated package directories whose tests run as well")
	only := flag.String("file", "", "mutate only files that match")
	allow := flag.Int("allow", 0, "number of survivors to accept")
	jobs := flag.Int("jobs", max(runtime.NumCPU()/3, 1), "mutations to test at once")
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	survivors, err := run(flag.Arg(0), strings.FieldsFunc(*by, func(r rune) bool { return r == ',' }), regexp.MustCompile(*only), *jobs)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if survivors > *allow {
		os.Exit(1)
	}
}

func run(dir string, by []string, only *regexp.Regexp, jobs int) (int, error) {
	scratch, err := os.MkdirTemp("", "mutate")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(scratch)
	if err := instrument(dir, scratch, only); err != nil {
		return 0, err
	}
	var suites []suite
	for i, d := range append([]string{dir}, by...) {
		s := suite{dir: d, binary: filepath.Join(scratch, "test"+strconv.Itoa(i))}
		if out, err := exec.CommandContext(context.Background(), "go", "test", "-c", "-overlay", filepath.Join(scratch, "overlay.json"), "-o", s.binary, "./"+filepath.ToSlash(filepath.Clean(d))).CombinedOutput(); err != nil {
			return 0, fmt.Errorf("build %s: %s", d, out)
		}
		out, err := s.command(context.Background(), "-test.list", ".").Output()
		if err != nil {
			return 0, err
		}
		for name := range strings.FieldsSeq(string(out)) {
			if strings.HasPrefix(name, "Test") || strings.HasPrefix(name, "Fuzz") {
				s.tests = append(s.tests, name)
			}
		}
		suites = append(suites, s)
	}
	reached := make([][]testRun, len(mutants))
	var failed error
	var mu sync.Mutex
	var work []func()
	for i, s := range suites {
		for _, name := range s.tests {
			work = append(work, func() {
				hits, start := filepath.Join(scratch, "hits-"+strconv.Itoa(i)+name), time.Now()
				c := s.command(context.Background(), "-test.run", "^"+name+"$")
				c.Env = append(os.Environ(), "TFCK_MUTANT_HITS="+hits)
				out, err := c.CombinedOutput()
				took := time.Since(start)
				data, _ := os.ReadFile(hits)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					failed = fmt.Errorf("%s fails without a mutation: %s", name, out)
				}
				for id := range strings.FieldsSeq(string(data)) {
					if n, err := strconv.Atoi(id); err == nil {
						reached[n] = append(reached[n], testRun{i, name, took})
					}
				}
			})
		}
	}
	parallel(work, jobs)
	if failed != nil {
		return 0, failed
	}
	work = nil
	survived := make([]bool, len(mutants))
	unreached := 0
	for id := 1; id < len(mutants); id++ {
		if len(reached[id]) == 0 {
			unreached++
			continue
		}
		work = append(work, func() {
			if survived[id] = !killed(suites, id, reached[id]); survived[id] {
				// Not "FILE:LINE:COLUMN: TEXT", which GitHub shows as an error.
				fmt.Printf("survived: %s at %s\n", mutants[id].what, mutants[id].where)
			}
		})
	}
	parallel(work, jobs)
	n := 0
	for _, yes := range survived {
		if yes {
			n++
		}
	}
	for id, m := range mutants[1:] {
		if len(reached[id+1]) == 0 {
			fmt.Printf("unreached %s: %s\n", m.where, m.what)
		}
	}
	fmt.Printf("%s: %d mutations, %d killed, %d survived, %d not reached\n", dir, len(mutants)-1, len(work)-n, n, unreached)
	return n + unreached, nil
}

// killers counts the mutations that each test noticed.
var killers = struct {
	sync.Mutex
	by map[string]int
}{by: map[string]int{}}

var failure = regexp.MustCompile(`(?m)^--- FAIL: (\w+)`)

// killed runs the tests that reach a mutation: first the three that noticed
// most, then the quick ones, then the rest. A test that does not end has
// noticed it as well.
func killed(suites []suite, id int, tests []testRun) bool {
	killers.Lock()
	score := maps.Clone(killers.by)
	killers.Unlock()
	tests = slices.Clone(tests)
	slices.SortStableFunc(tests, func(a, b testRun) int {
		return cmp.Or(cmp.Compare(score[b.name], score[a.name]), cmp.Compare(a.took, b.took))
	})
	first := min(3, len(tests))
	rest := tests[first:]
	slices.SortStableFunc(rest, func(a, b testRun) int { return cmp.Compare(a.took, b.took) })
	quick, total := 0, time.Duration(0)
	for quick < len(rest) && total < time.Second {
		total += rest[quick].took
		quick++
	}
	return runKills(suites, id, tests[:first]) || runKills(suites, id, rest[:quick]) || runKills(suites, id, rest[quick:])
}

func runKills(suites []suite, id int, tests []testRun) bool {
	for i, s := range suites {
		var names []string
		limit := 20 * time.Second
		for _, t := range tests {
			if t.suite == i {
				names = append(names, t.name)
				limit += 5 * t.took
			}
		}
		if len(names) == 0 {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		c := s.command(ctx, "-test.short", "-test.failfast", "-test.timeout", limit.String(), "-test.run", "^("+strings.Join(names, "|")+")$")
		c.Env = append(os.Environ(), "TFCK_MUTANT="+strconv.Itoa(id))
		out, err := c.CombinedOutput()
		cancel()
		if err != nil {
			if m := failure.FindSubmatch(out); m != nil {
				killers.Lock()
				killers.by[string(m[1])]++
				killers.Unlock()
			}
			return true
		}
	}
	return false
}

func (s suite) command(ctx context.Context, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, s.binary, args...)
	c.Dir = s.dir
	return c
}

func parallel(work []func(), jobs int) {
	slots := make(chan struct{}, jobs)
	var wg sync.WaitGroup
	for _, f := range work {
		slots <- struct{}{}
		wg.Go(func() {
			f()
			<-slots
		})
	}
	wg.Wait()
}

func instrument(dir, scratch string, only *regexp.Regexp) error {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return err
	}
	overlay := map[string]string{}
	name := ""
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		name = f.Name.Name
		if !only.MatchString(filepath.Base(path)) {
			continue
		}
		out := filepath.Join(scratch, filepath.Base(path))
		if err := os.WriteFile(out, mutateFile(fset, f, src), 0600); err != nil {
			return err
		}
		overlay[path] = out
	}
	if len(mutants) == 1 {
		return fmt.Errorf("nothing to mutate in %s", dir)
	}
	out := filepath.Join(scratch, "support.go")
	if err := os.WriteFile(out, fmt.Appendf(nil, support, name, len(mutants)), 0600); err != nil {
		return err
	}
	overlay[filepath.Join(dir, "mutate_support.go")] = out
	data, err := json.Marshal(map[string]any{"Replace": overlay})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(scratch, "overlay.json"), data, 0600)
}

// mutateFile only inserts text, so that positions in messages stay close to
// the source.
func mutateFile(fset *token.FileSet, f *ast.File, src []byte) []byte {
	type insertion struct {
		at, order int
		text      string
	}
	var ins []insertion
	n := 0
	offset := func(p token.Pos) int { return fset.Position(p).Offset }
	text := func(n ast.Node) string { return string(src[offset(n.Pos()):offset(n.End())]) }
	wrap := func(node ast.Node, what, before, after string) {
		mutants = append(mutants, mutant{fset.Position(node.Pos()).String(), what})
		id := strconv.Itoa(len(mutants) - 1)
		n++
		// Nodes come outer first: an inner one starts later and ends earlier.
		ins = append(ins, insertion{offset(node.Pos()), n, strings.ReplaceAll(before, "#", id)}, insertion{offset(node.End()), -n, strings.ReplaceAll(after, "#", id)})
	}
	simple := func(e ast.Expr) bool {
		ok := true
		ast.Inspect(e, func(n ast.Node) bool {
			if c, call := n.(*ast.CallExpr); call {
				id, builtin := c.Fun.(*ast.Ident)
				ok = ok && builtin && id.Name == "len"
			}
			if _, fn := n.(*ast.FuncLit); fn {
				ok = false
			}
			return ok
		})
		return ok
	}
	flip := map[token.Token]token.Token{token.LSS: token.LEQ, token.LEQ: token.LSS, token.GTR: token.GEQ, token.GEQ: token.GTR}
	var statement func(ast.Stmt)
	statements := func(list []ast.Stmt) {
		for _, s := range list {
			statement(s)
		}
	}
	statement = func(s ast.Stmt) {
		switch s := s.(type) {
		case *ast.ExprStmt, *ast.IncDecStmt, *ast.SendStmt:
			wrap(s, "without "+firstLine(text(s)), "if !mutateOn(#) { ", " }")
		case *ast.AssignStmt:
			if s.Tok != token.DEFINE {
				wrap(s, "without "+firstLine(text(s)), "if !mutateOn(#) { ", " }")
			}
		case *ast.BranchStmt:
			if s.Tok == token.CONTINUE || s.Tok == token.BREAK && s.Label == nil {
				wrap(s, "without "+text(s), "if !mutateOn(#) { ", " }")
			}
		}
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			switch x := node.(type) {
			case *ast.BlockStmt:
				statements(x.List)
			case *ast.CaseClause:
				statements(x.Body)
			case *ast.CommClause:
				statements(x.Body)
			case *ast.IfStmt:
				if b, ok := x.Cond.(*ast.BinaryExpr); !ok || b.Op != token.LAND && b.Op != token.LOR {
					wrap(x.Cond, "negated "+firstLine(text(x.Cond)), "mutateNot(#, ", ")")
				}
			case *ast.BinaryExpr:
				switch x.Op {
				case token.LAND:
					wrap(x.X, "true instead of "+firstLine(text(x.X)), "(mutateOn(#) || ", ")")
					wrap(x.Y, "true instead of "+firstLine(text(x.Y)), "(mutateOn(#) || ", ")")
				case token.LOR:
					wrap(x.X, "false instead of "+firstLine(text(x.X)), "(!mutateOn(#) && (", "))")
					wrap(x.Y, "false instead of "+firstLine(text(x.Y)), "(!mutateOn(#) && (", "))")
				default:
					if op, ok := flip[x.Op]; ok && simple(x) {
						other := text(x.X) + " " + op.String() + " " + text(x.Y)
						wrap(x, other, "mutateOther(#, ", ", "+other+")")
					}
				}
			}
			return true
		})
	}
	slices.SortFunc(ins, func(a, b insertion) int {
		if a.at != b.at {
			return a.at - b.at
		}
		return a.order - b.order // Ends come before starts, and inner ends first.
	})
	var out bytes.Buffer
	last := 0
	for _, i := range ins {
		out.Write(src[last:i.at])
		out.WriteString(i.text)
		last = i.at
	}
	out.Write(src[last:])
	return out.Bytes()
}

func firstLine(s string) string {
	line, _, more := strings.Cut(s, "\n")
	if more {
		line += " ..."
	}
	return line
}
