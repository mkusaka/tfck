package crosscheck

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/crc64"
	"io"
	"maps"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	hjson "github.com/hashicorp/hcl/v2/json"
	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/fix"
	"github.com/mkusaka/tfck/internal/provider"
)

// A crashFail is a broken promise: which one, at which entry point, and where.
type crashFail struct{ Oracle, Entry, Site, Detail string }

func (f crashFail) key() string { return f.Oracle + " " + f.Entry + " " + f.Site }

type crashRun struct {
	crashCase
	ctx       context.Context
	dir, root string // The tree, and the root module in it.
	base      string
	dirs      []string // Directories with configuration below the root.
	schema    *provider.Registry
	rng       *rand.Rand
	entry     string
	twice     string // Set in the site of a duplicate edit where a name is declared twice.
	published map[string][]any
	out       []crashFail
}

func (r *crashRun) fail(oracle, site, format string, args ...any) {
	detail := strings.ReplaceAll(fmt.Sprintf(format, args...), r.dir, "$TMP")
	if len(detail) > 1500 {
		detail = detail[:1500] + "..."
	}
	f := crashFail{oracle, r.entry, site, detail}
	if !slices.ContainsFunc(r.out, func(o crashFail) bool { return o.key() == f.key() }) {
		r.out = append(r.out, f)
	}
}

var crashFrame = regexp.MustCompile(`(?m)^github\.com/mkusaka/tfck/internal/((?:analysis|lsp|fix|provider|pattern|selector|builtin|marks|query|graph|rule)[./].*)\([^()]*\)$`)

// crashSite names the first function of the code under test on a stack.
func crashSite(stack string) string {
	if at := strings.Index(stack, "panic("); at >= 0 {
		stack = stack[at:]
	}
	if m := crashFrame.FindStringSubmatch(stack); m != nil {
		return m[1]
	}
	if m := regexp.MustCompile(`(?m)^github\.com/[^\n]*`).FindString(stack); m != "" {
		return m[:strings.LastIndexByte(m+"(", '(')]
	}
	return "?"
}

// step runs one entry point. Where Only selects another one, it is skipped.
func (r *crashRun) step(entry string, f func()) {
	if r.Only != "" && r.Only != entry {
		return
	}
	r.entry = entry
	// Each entry point draws the same numbers alone as in a whole run.
	r.rng = rand.New(rand.NewPCG(r.Seed, crc64.Checksum([]byte(entry), crc64.MakeTable(crc64.ISO))))
	defer func() {
		if p := recover(); p != nil {
			stack := string(debug.Stack())
			r.fail("panic", crashSite(stack), "%v\n%s", p, stack)
		}
	}()
	f()
}

// crashWrite replaces a directory with the files.
func crashWrite(dir string, files map[string]string) {
	_ = os.RemoveAll(dir)
	_ = os.MkdirAll(dir, 0o755)
	for name, text := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if filepath.IsLocal(filepath.FromSlash(name)) && os.MkdirAll(filepath.Dir(p), 0o755) == nil {
			_ = os.WriteFile(p, []byte(text), 0o644)
		}
	}
}

// crashExecute runs every entry point on a case and returns what broke.
func crashExecute(c crashCase, dir string) []crashFail {
	dir, _ = filepath.EvalSymlinks(dir)
	r := &crashRun{crashCase: c, ctx: context.Background(), dir: dir, root: filepath.Join(dir, "new"), base: filepath.Join(dir, "base")}
	crashWrite(r.root, c.Files)
	crashWrite(r.base, c.Base)
	seen := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(c.Files)) {
		if d := filepath.Join(r.root, filepath.FromSlash(path.Dir(name))); crashConfig(name) && !seen[d] {
			seen[d] = true
			r.dirs = append(r.dirs, d)
		}
	}
	r.step("load", r.load)
	if r.schema == nil {
		r.schema, _ = provider.Load("", "")
	}
	r.markTwice()
	r.step("analyze", r.analyze)
	r.step("repository", r.repository)
	r.step("fix", r.fix)
	r.step("lsp", r.serve)
	r.step("workspace", r.workspace)
	r.step("edit", r.edit)
	return r.out
}

// markTwice notes whether a module declares a name twice. A panic here is
// left to the steps, which run the same analysis.
func (r *crashRun) markTwice() {
	defer func() { _ = recover() }()
	for _, dir := range r.dirs {
		if found, _ := r.state(dir); slices.Contains(found, "error TFCK_DUPLICATE") {
			r.twice = " of a name declared twice"
		}
	}
}

func (r *crashRun) load() {
	at := func(name string) string {
		if _, ok := r.Files[name]; !ok {
			return ""
		}
		return filepath.Join(r.root, name)
	}
	schema, catalog := at("schema.json"), at("catalog.json")
	if schema == "" && catalog == "" {
		return
	}
	reg, err := provider.Load(schema, catalog)
	_, again := provider.Load(schema, catalog)
	if fmt.Sprint(err) != fmt.Sprint(again) {
		r.fail("determinism", "provider.Load", "%v, then %v", err, again)
	}
	if err != nil {
		reg, _ = provider.Load(schema, "")
	}
	r.schema = reg
}

var crashCodes = []string{"TFCK_UNUSED", "TFCK_UNTYPED", "TFCK_REFERENCE", "TFCK_TYPE", "TFCK_TRY", "TFCK_UNMOVED"}

// options makes one combination of what a caller can set.
func (r *crashRun) options(bits int) analysis.Options {
	opt := analysis.Options{Root: r.root, Provider: r.schema,
		Strict: bits&1 != 0, Concrete: bits&2 != 0, Cases: bits&4 != 0, Trace: bits&8 != 0, FixSources: bits&16 != 0, IgnoreEnvironment: bits&32 != 0}
	if bits&64 != 0 {
		opt.Base = r.base
	}
	if bits&128 != 0 {
		for _, name := range slices.Sorted(maps.Keys(r.Files)) {
			if strings.HasSuffix(name, ".tfvars") || strings.HasSuffix(name, ".tfvars.json") {
				opt.Vars = append(opt.Vars, filepath.Join(r.root, filepath.FromSlash(name)))
			}
		}
	}
	if bits&256 != 0 {
		// An expression of the configuration, as a query can name one.
		var values []string
		for _, name := range slices.Sorted(maps.Keys(r.Files)) {
			for _, v := range crashRanges(r.Files[name]) {
				if v.kind == "value" {
					values = append(values, r.Files[name][v.start:v.end])
				}
			}
		}
		if len(values) > 0 {
			opt.Query = values[bits/512%len(values)]
		}
	}
	if bits&1024 != 0 {
		opt.Rules = map[string]string{}
		for i, code := range crashCodes {
			opt.Rules[code] = []string{"off", "error", "warning"}[(bits/2048+i)%3]
		}
	}
	if bits&4096 != 0 {
		opt.Unused = map[string]map[string]string{r.root: {"var.v0": "unused", "output.o0": "unused", "": "unused", "module.m": "x"}}
	}
	return opt
}

func crashRender(report analysis.Report, err error) string {
	b, e := json.Marshal([]any{report, report.Nodes, report.Answer, report.InSource, report.LocalDirs, fmt.Sprint(err), slices.Sorted(maps.Keys(report.Sources))})
	if e != nil {
		return "unprintable: " + e.Error()
	}
	return string(b)
}

func crashDiff(a, b string) string {
	i := 0
	for i < min(len(a), len(b)) && a[i] == b[i] {
		i++
	}
	from := max(0, i-200)
	return fmt.Sprintf("first: ...%.400s\nthen:  ...%.400s", a[from:], b[from:])
}

// check looks at a report for a recovered panic and for ranges outside files.
func (r *crashRun) check(report analysis.Report) {
	for _, d := range report.Diagnostics {
		if d.Message == "Expression evaluation unavailable" {
			r.fail("recovered", "analysis.eval", "%s %s:%d:%d", d.Message, d.Range.File, d.Range.Line, d.Range.Column)
		}
		g := d.Range
		src, ok := report.Sources[g.File]
		if g.Line < 0 || g.Column < 0 || g.EndLine < g.Line || g.EndLine == g.Line && g.EndColumn < g.Column || ok && g.EndLine > bytes.Count(src, []byte("\n"))+bytes.Count(src, []byte("\r"))+2 {
			r.fail("bounds", "analysis "+d.Code, "%+v of %d bytes", g, len(src))
		}
	}
}

func (r *crashRun) analyze() {
	combos := []int{r.rng.IntN(8192) | 64, r.rng.IntN(8192)}
	if r.Only != "" {
		combos = append(combos, 64, 64|4|1, 64|2|128, 8|16, 256|4, 1024|4096)
		for range 12 {
			combos = append(combos, r.rng.IntN(8192))
		}
	}
	cache := new(analysis.SyntaxCache)
	for _, bits := range combos {
		opt := r.options(bits)
		report, err := analysis.Analyze(r.ctx, opt)
		r.check(report)
		cold := crashRender(report, err)
		if again := crashRender(analysis.Analyze(r.ctx, opt)); again != cold {
			r.fail("determinism", "analysis", "options %d\n%s", bits, crashDiff(cold, again))
		}
		// A cache that has seen other content of the same names changes nothing.
		opt.Cache = cache
		other := opt
		other.Root, other.Base, other.Vars, other.Unused = r.base, "", nil, nil
		_, _ = analysis.Analyze(r.ctx, other)
		_, _ = analysis.Analyze(r.ctx, opt)
		if warm := crashRender(analysis.Analyze(r.ctx, opt)); warm != cold {
			r.fail("cache", "analysis", "options %d\n%s", bits, crashDiff(cold, warm))
		}
	}
	// The comparison in the other direction.
	report, _ := analysis.Analyze(r.ctx, analysis.Options{Root: r.base, Base: r.root, Provider: r.schema})
	r.check(report)
}

func (r *crashRun) repository() {
	roots := []string{"missing"}
	for _, d := range r.dirs {
		rel, _ := filepath.Rel(r.root, d)
		roots = append(roots, rel)
	}
	if r.rng.IntN(2) == 0 {
		roots = roots[1:]
	}
	first := crashRender(analysis.CheckRepository(r.ctx, r.root, roots, nil))
	if again := crashRender(analysis.CheckRepository(r.ctx, r.root, roots, new(analysis.Disk))); again != first {
		r.fail("determinism", "analysis.CheckRepository", "%s", crashDiff(first, again))
	}
}

// crashParses reports whether a file is syntactically valid.
func crashParses(name string, src []byte) bool {
	var ds hcl.Diagnostics
	if strings.HasSuffix(name, ".json") {
		_, ds = hjson.Parse(src, name)
	} else {
		_, ds = hclsyntax.ParseConfig(src, name, hcl.InitialPos)
	}
	return !ds.HasErrors()
}

func (r *crashRun) fix() {
	opt := r.options(r.rng.IntN(8192) &^ (64 | 256))
	opt.Strict = true
	unsafe := r.rng.IntN(2) == 0 || r.Only != ""
	run := func() (fix.Result, string, error) {
		result, err := fix.Plan(r.ctx, opt, unsafe, fix.Limit{}, io.Discard)
		var diff bytes.Buffer
		if err == nil {
			err = result.Diff(&diff, func(name string) string { return name })
		}
		b, _ := json.Marshal(result.Edits)
		return result, string(b) + "\n" + diff.String(), err
	}
	result, first, err := run()
	if _, again, _ := run(); again != first {
		r.fail("determinism", "fix.Plan", "unsafe %v\n%s", unsafe, crashDiff(first, again))
	}
	for i, e := range result.Edits {
		g := e.Range
		if g.Line < 1 || g.Column < 1 || g.EndLine < g.Line || g.EndLine == g.Line && g.EndColumn < g.Column {
			r.fail("bounds", "fix.Plan", "%+v", e)
		}
		for _, o := range result.Edits[:i] {
			before := func(l1, c1, l2, c2 int) bool { return l1 < l2 || l1 == l2 && c1 < c2 }
			if o.File == e.File && before(g.Line, g.Column, o.Range.EndLine, o.Range.EndColumn) && before(o.Range.Line, o.Range.Column, g.EndLine, g.EndColumn) {
				r.fail("overlap", "fix.Plan", "%+v and %+v", o, e)
			}
		}
	}
	if err != nil || len(result.Edits) == 0 {
		return
	}
	defer crashWrite(r.root, r.Files)
	if result.Write(r.ctx, r.root) != nil {
		return
	}
	for name, old := range r.Files {
		b, err := os.ReadFile(filepath.Join(r.root, name))
		if err == nil && crashConfig(name) && crashParses(name, []byte(old)) && !crashParses(name, b) {
			r.fail("parse", "fix.Write", "%s after repairs:\n%s", name, b)
		}
	}
}
