package crosscheck

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/fix"
	"github.com/mkusaka/tfck/internal/lsp"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/mkusaka/tfck/internal/provider/source"
)

const metaSeeds = 24

type metaRun struct {
	t                  *testing.T
	disk, edited, base string
	registry           *provider.Registry
	cache              *analysis.SyntaxCache
	previous           map[string]metaTree
}

type metaRelation struct {
	name string
	mode uint16
}

const (
	metaStrict uint16 = 1 << iota
	metaCases
	metaConcrete
	metaBase
	metaUnused
	metaVars
	metaTrace
	metaQuery
	metaRules
	metaFixSources
	metaEnvironment
	metaCold
	metaBuiltinOnly
)

// metaDir resolves links, as the command does: unused declarations are keyed
// by directory, and would otherwise go unchecked where /tmp is a link.
func metaDir(t *testing.T) string {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestMeta(t *testing.T) {
	t.Setenv("TF_VAR_item", "true")
	n := 1
	if s := os.Getenv("TFCK_CROSSCHECK"); s != "" {
		var err error
		n, err = strconv.Atoi(s)
		if err != nil || n < 1 || n > int(^uint(0)>>1)/metaSeeds {
			t.Fatalf("TFCK_CROSSCHECK must be a positive iteration multiplier, got %q", s)
		}
	}
	reg, err := provider.Load("../analysis/testdata/language_schema.json", "")
	if err != nil {
		t.Fatal(err)
	}
	corpus := metaCorpus(t)
	for _, name := range []string{"parens", "operand", "long", "json", "split", "join", "reverse", "overlay", "virtual", "rename", "lsp-rename", "comments", "strings", "defaults", "fix", "unsafe-fix"} {
		t.Run(name, func(t *testing.T) {
			r := &metaRun{t: t, disk: metaDir(t), edited: metaDir(t), base: metaDir(t), registry: reg, cache: new(analysis.SyntaxCache), previous: map[string]metaTree{}}
			reported := map[string]bool{}
			check := func(seed uint64, in metaInput) {
				mode := uint16(seed*0x5bd1) & (metaStrict | metaCases | metaConcrete | metaUnused | metaVars | metaTrace | metaQuery | metaRules | metaFixSources)
				// Cross every public option separately with overlays; also sample mixtures.
				var modes = []uint16{mode&^(metaConcrete|metaQuery|metaVars|metaRules|metaFixSources) | metaStrict | metaCases}
				if name == "overlay" || name == "virtual" {
					modes = []uint16{metaStrict | metaCases | metaBase, mode | metaBase}
					if seed < metaSeeds {
						for bit := metaStrict; bit <= metaBuiltinOnly; bit <<= 1 {
							if bit == metaEnvironment {
								modes = append(modes, metaConcrete|bit)
							} else {
								modes = append(modes, bit)
							}
						}
					}
				} else if name == "fix" || name == "unsafe-fix" {
					modes = []uint16{mode & (metaStrict | metaConcrete | metaRules)}
				}
				for _, mode := range modes {
					rel := metaRelation{name, mode}
					for _, d := range r.compare(in, rel) {
						// Minimize only once per identical generated workspace and failure class.
						key := metaKey(in, rel, d.kind)
						if reported[key] {
							continue
						}
						reported[key] = true
						minimal := r.shrink(in, rel, d.kind)
						key = metaKey(minimal, rel, d.kind)
						if reported[key] && key != metaKey(in, rel, d.kind) {
							continue
						}
						reported[key] = true
						if _, open := metaOpen[key]; open {
							continue
						}
						d = metaFind(r.compare(minimal, rel), d.kind)
						t.Errorf("seed=%d mode=%#x %s key=%s\n%s\n%s", seed, mode, d.kind, key, d.detail, minimal)
					}
				}
			}
			for i, in := range corpus {
				check(uint64(metaSeeds+i)|1<<63, in)
			}
			for i := range metaSeeds * n {
				seed := firstSeed(t) + uint64(i)
				check(seed, metaGenerate(seed))
			}
		})
	}
}

func (r *metaRun) stage(dir string, files metaTree) {
	r.t.Helper()
	old := r.previous[dir]
	for name := range old {
		if _, ok := files[name]; !ok {
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				r.t.Fatal(err)
			}
		}
	}
	for name, text := range files {
		if prior, ok := old[name]; ok && prior == text {
			continue
		}
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			r.t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0600); err != nil {
			r.t.Fatal(err)
		}
	}
	r.previous[dir] = maps.Clone(files)
}

func metaDirs(dir string, files metaTree) []string {
	dirs := map[string]bool{}
	for name := range files {
		if strings.HasSuffix(name, ".tf") || strings.HasSuffix(name, ".tf.json") {
			dirs[filepath.Join(dir, filepath.Dir(name))] = true
		}
	}
	return slices.Sorted(maps.Keys(dirs))
}

func (r *metaRun) options(in metaInput, rel metaRelation, dir string, disk, effective metaTree) analysis.Options {
	mode := rel.mode
	o := analysis.Options{Cache: r.cache, Disk: new(analysis.Disk), Root: dir, Provider: r.registry, IgnoreEnvironment: mode&metaEnvironment == 0,
		Strict: mode&metaStrict != 0, Cases: mode&metaCases != 0, Concrete: mode&metaConcrete != 0,
		Trace: mode&metaTrace != 0, FixSources: mode&metaFixSources != 0,
		Source: provider.SourceFacts{Types: map[string]source.Facts{"registry.terraform.io/hashicorp/ex/ex_db": {Replace: []string{"name"}}}}}
	o.BaseSource = o.Source
	if mode&metaCold != 0 {
		o.Cache, o.Disk = nil, nil
	}
	if mode&metaBuiltinOnly != 0 {
		o.Provider = nil
	}
	if disk != nil {
		o.Files = map[string][]byte{}
		for name := range disk {
			o.Files[name] = nil
		}
		for name, text := range effective {
			o.Files[name] = []byte(text)
		}
	}
	if mode&metaRules != 0 {
		o.Rules = map[string]string{"TFCK_LEGACY": "warn", "TFCK_COMPARE": "error", "TFCK_CAN": "off"}
	}
	if mode&metaBase != 0 && in.base != nil {
		o.Base = r.base
	}
	if mode&metaUnused != 0 {
		dirs := metaDirs(dir, effective)
		// Workspace.Unused is disk-only; use the equivalent materialized tree, rebase its directory keys.
		from := dir
		if disk != nil {
			from = r.disk
			dirs = metaDirs(from, effective)
		}
		unused := lsp.OpenWorkspace(r.t.Context(), from, dirs, dirs, func(string) bool { return true }).Unused()
		o.Unused = map[string]map[string]string{}
		for name, reasons := range unused {
			rel, err := filepath.Rel(from, name)
			if err != nil {
				r.t.Fatal(err)
			}
			o.Unused[filepath.Join(dir, rel)] = reasons
		}
	}
	if mode&metaVars != 0 {
		for _, name := range slices.Sorted(maps.Keys(effective)) {
			if strings.HasSuffix(name, ".tfvars") || strings.HasSuffix(name, ".tfvars.json") {
				o.Vars = []string{name}
				break
			}
		}
	}
	if mode&metaQuery != 0 {
		o.Query = "try(var.item, null)"
	}
	return o
}

func metaRoot(files metaTree) bool {
	return slices.ContainsFunc(slices.Collect(maps.Keys(files)), func(s string) bool {
		return path.Dir(s) == "." && (strings.HasSuffix(s, ".tf") || strings.HasSuffix(s, ".tf.json"))
	})
}

func (r *metaRun) analyze(in metaInput, rel metaRelation, dir string, disk, effective metaTree) ([]analysis.Diagnostic, error) {
	if in.repository {
		// CheckRepository has no Files option. Its own disk/cache parity is still testable.
		x, err := analysis.CheckRepository(r.t.Context(), dir, []string{"writer", "reader"}, new(analysis.Disk))
		return x.Diagnostics, err
	}
	x, err := analysis.Analyze(r.t.Context(), r.options(in, rel, dir, disk, effective))
	return x.Diagnostics, err
}

func (r *metaRun) compare(in metaInput, rel metaRelation) []metaDelta {
	src := in.head
	if len(src) == 0 || (!in.repository && !metaRoot(src)) {
		return nil
	}
	if in.repository && slices.Contains([]string{"overlay", "virtual", "rename", "lsp-rename", "fix", "unsafe-fix"}, rel.name) {
		return nil
	}
	if rel.name == "fix" || rel.name == "unsafe-fix" {
		return r.fixes(in, rel)
	}
	var file, old, fresh string
	how := rel.name
	if how == "rename" || how == "lsp-rename" {
		for _, name := range slices.Sorted(maps.Keys(src)) {
			if b := metaParse(name, src[name]); b != nil && path.Dir(name) == "." && strings.HasSuffix(name, ".tf") {
				for _, block := range b.Blocks {
					if block.Type == "variable" && len(block.Labels) == 1 {
						file, old = name, block.Labels[0]
						break
					}
				}
			}
			if old != "" {
				break
			}
		}
		if old == "" {
			return nil
		}
		fresh = "crosscheck_input"
		for slices.ContainsFunc(slices.Collect(maps.Values(src)), func(s string) bool { return strings.Contains(s, fresh) }) {
			fresh += "_new"
		}
		how = "rename"
	}
	w := metaRewrite{files: src}
	overlay := how == "overlay" || how == "virtual"
	if !overlay {
		w = metaRewrites(src, how, old, fresh)
		if maps.Equal(src, w.files) || !metaValid(w.files) {
			return nil
		}
	}
	r.stage(r.disk, src)
	if how == "rename" && rel.name == "lsp-rename" {
		return r.rename(src, w.files, file, old, fresh)
	}
	if rel.mode&metaBase != 0 && in.base != nil {
		r.stage(r.base, in.base)
	}
	var behind metaTree
	if overlay {
		behind = metaTree{}
		if how == "overlay" {
			for name := range src {
				behind[name] = "" // Known disk entries, but no effective text.
			}
			maps.Copy(behind, in.base)
		}
		r.stage(r.edited, behind)
	} else {
		r.stage(r.edited, w.files)
	}
	want, a := r.analyze(in, rel, r.disk, nil, src)
	got, b := r.analyze(in, rel, r.edited, behind, w.files)
	if a != nil || b != nil {
		if fmt.Sprint(a) == fmt.Sprint(b) {
			return nil
		}
		return []metaDelta{{"error", fmt.Sprintf("expected error %v; got %v", a, b)}}
	}
	before := metaFindings(src, src, nil, w.coarse, "", "")
	after := metaFindings(w.files, src, w.pos, w.coarse, old, fresh)
	return metaDiff(before, after, want, got, how, src)
}

func metaValid(files metaTree) bool {
	for name, text := range files {
		if metaNative(name) && metaParse(name, text) == nil {
			return false
		}
	}
	return true
}

func (r *metaRun) rename(src, want metaTree, file, old, fresh string) []metaDelta {
	b := metaParse(file, src[file])
	decl := slices.IndexFunc(b.Blocks, func(b *hclsyntax.Block) bool { return b.Type == "variable" && len(b.Labels) == 1 && b.Labels[0] == old })
	at := b.Blocks[decl].LabelRanges[0].Start
	dirs := metaDirs(r.disk, src)
	w := lsp.OpenWorkspace(r.t.Context(), r.disk, dirs, dirs, func(string) bool { return true })
	c, err := w.Rename(lsp.Query{File: filepath.Join(r.disk, file), Line: at.Line, Column: at.Column + 1}, fresh)
	if err != nil {
		return []metaDelta{{"rename-error", fmt.Sprintf("expected a rename of %s; got %v", old, err)}}
	}
	edits := map[string][]metaEdit{}
	for _, e := range c.Edits {
		text, ok := src[e.File]
		i := metaOffset(text, e.Line, e.Column)
		if !ok || i < 0 || !strings.HasPrefix(text[i:], e.Old) {
			return []metaDelta{{"rename-span", fmt.Sprintf("bad rename span: %+v", e)}}
		}
		edits[e.File] = append(edits[e.File], metaEdit{i, i + len(e.Old), e.New})
	}
	for _, name := range slices.Sorted(maps.Keys(src)) {
		w := metaRewrite{files: metaTree{}, pos: map[string][]metaPos{}}
		w.put(name, name, src[name], 0, edits[name])
		if w.files[name] != want[name] {
			return []metaDelta{{"rename-edit", fmt.Sprintf("%s expected:\n%s\ngot:\n%s", name, want[name], w.files[name])}}
		}
	}
	return nil
}

func (r *metaRun) fixes(in metaInput, rel metaRelation) []metaDelta {
	src := in.head
	r.stage(r.disk, src)
	o := r.options(in, rel, r.disk, nil, src)
	p, err := fix.Plan(r.t.Context(), o, rel.name == "unsafe-fix", fix.Limit{}, io.Discard)
	if err != nil {
		return []metaDelta{{"fix-plan", err.Error()}}
	}
	if len(p.Edits) == 0 {
		return nil
	}
	old, err := analysis.Analyze(r.t.Context(), o)
	if err != nil {
		r.t.Fatal(err)
	}
	// Plan deliberately verifies with ordinary severities and fixable source ranges.
	audit := o
	audit.Rules, audit.FixSources = nil, true
	targets, err := analysis.Analyze(r.t.Context(), audit)
	if err != nil {
		r.t.Fatal(err)
	}
	r.stage(r.edited, src)
	if err := p.Write(r.t.Context(), r.edited); err != nil {
		return []metaDelta{{"fix-write", err.Error()}}
	}
	w := metaRewrite{files: metaTree{}, pos: map[string][]metaPos{}, coarse: true}
	edits := map[string][]metaEdit{}
	for _, e := range p.Edits {
		a := metaOffset(src[e.File], e.Range.Line, e.Range.Column)
		b := metaOffset(src[e.File], e.Range.EndLine, e.Range.EndColumn)
		if a < 0 || b < a {
			return []metaDelta{{"fix-span:" + e.Code, fmt.Sprintf("invalid edit %+v", e)}}
		}
		edits[e.File] = append(edits[e.File], metaEdit{a, b, e.Replacement})
	}
	for name, text := range src {
		w.put(name, name, text, 0, edits[name])
		actual, err := os.ReadFile(filepath.Join(r.edited, name))
		if err != nil || string(actual) != w.files[name] {
			return []metaDelta{{"fix-write", fmt.Sprintf("%s: returned edits and written bytes differ", name)}}
		}
	}
	r.previous[r.edited] = maps.Clone(w.files)
	o = r.options(in, rel, r.edited, nil, w.files)
	now, err := analysis.Analyze(r.t.Context(), o)
	if err != nil {
		return []metaDelta{{"fix-analyze", err.Error()}}
	}
	before := metaFindings(src, src, nil, true, "", "")
	after := metaFindings(w.files, src, w.pos, true, "", "")
	ids := map[string]bool{}
	for _, e := range p.Edits {
		ids[e.ID] = true
	}
	var deltas []metaDelta
	for _, d := range targets.Diagnostics {
		if ids[d.ID] && slices.ContainsFunc(now.Diagnostics, func(a analysis.Diagnostic) bool {
			x, y := before(d), after(a)
			return x.code == y.code && x.message == y.message && x.at == y.at
		}) {
			deltas = append(deltas, metaDelta{"fix-remains:" + d.Code, fmt.Sprintf("expected finding to disappear; still found %v", before(d))})
		}
	}
	for _, d := range metaDiff(before, after, old.Diagnostics, now.Diagnostics, "fix", src) {
		if strings.HasPrefix(d.kind, "new:") {
			deltas = append(deltas, d)
		}
	}
	second, err := fix.Plan(r.t.Context(), o, rel.name == "unsafe-fix", fix.Limit{}, io.Discard)
	if err != nil || len(second.Edits) != 0 {
		deltas = append(deltas, metaDelta{"fix-idempotence", fmt.Sprintf("expected no more edits; got %v (%v)", second.Edits, err)})
	}
	return deltas
}

type metaFinding struct {
	code, severity, certainty, message string
	at                                 metaPos
}

func (d metaFinding) String() string {
	return fmt.Sprintf("%s %s %s %q at %s+%d", d.code, d.severity, d.certainty, d.message, d.at.file, d.at.byte)
}

type metaDelta struct{ kind, detail string }

func metaFind(ds []metaDelta, kind string) metaDelta {
	for _, d := range ds {
		if d.kind == kind {
			return d
		}
	}
	return metaDelta{}
}

func metaDiff(before, after func(analysis.Diagnostic) metaFinding, want, got []analysis.Diagnostic, how string, src metaTree) (out []metaDelta) {
	a, b := map[metaFinding]int{}, map[metaFinding]int{}
	for _, d := range want {
		a[before(d)]++
	}
	for _, d := range got {
		b[after(d)]++
	}
	var missing, extra []metaFinding
	for d, n := range a {
		for range n - b[d] {
			missing = append(missing, d)
		}
	}
	for d, n := range b {
		for range n - a[d] {
			extra = append(extra, d)
		}
	}
	order := func(a, b metaFinding) int { return cmp.Compare(a.String(), b.String()) }
	slices.SortFunc(missing, order)
	slices.SortFunc(extra, order)
	add := func(kind, detail string) {
		if metaFind(out, kind).kind == "" {
			out = append(out, metaDelta{kind, detail})
		}
	}
	for _, d := range missing {
		i := slices.IndexFunc(extra, func(e metaFinding) bool {
			return e.code == d.code && e.message == d.message && e.severity == d.severity && e.certainty == d.certainty
		})
		if i >= 0 && how != "fix" {
			add("position:"+d.code, fmt.Sprintf("expected %s; got %s", d, extra[i]))
			extra = slices.Delete(extra, i, i+1)
		} else if how != "json" || !metaJSONLimit(d, src, false) {
			add("missing:"+d.code, "expected "+d.String()+"; not found after rewrite")
		}
	}
	for _, d := range extra {
		if how != "json" || !metaJSONLimit(d, src, true) {
			add("new:"+d.code, "expected no new finding; got "+d.String())
		}
	}
	return out
}

func metaOffset(s string, line, col int) int {
	if line < 1 || col < 1 {
		return -1
	}
	i := 0
	for range line - 1 {
		n := strings.IndexByte(s[i:], '\n')
		if n < 0 {
			return -1
		}
		i += n + 1
	}
	for range col - 1 {
		if i >= len(s) || s[i] == '\n' {
			return -1
		}
		_, n := utf8.DecodeRuneInString(s[i:])
		i += n
	}
	return i
}

func metaFindings(files, orig metaTree, positions map[string][]metaPos, coarse bool, old, fresh string) func(analysis.Diagnostic) metaFinding {
	spans := map[string][]hcl.Range{}
	if coarse {
		for name, text := range orig {
			if b := metaParse(name, text); b != nil {
				metaWalk(b, func(a *hclsyntax.Attribute, _ *hclsyntax.Block) { spans[name] = append(spans[name], a.SrcRange) }, func(b *hclsyntax.Block) { spans[name] = append(spans[name], b.Range()) })
			}
		}
	}
	return func(d analysis.Diagnostic) metaFinding {
		a := d.Range
		i := metaOffset(files[a.File], a.Line, a.Column)
		p := metaPos{a.File, i}
		if j := positions[a.File]; i >= 0 && i < len(j) {
			p = j[i]
		}
		if coarse {
			best := int(^uint(0) >> 1)
			for _, span := range spans[p.file] {
				if size := span.End.Byte - span.Start.Byte; span.Start.Byte <= p.byte && p.byte < span.End.Byte && size < best {
					best = size
					i = span.Start.Byte
				}
			}
			if best != int(^uint(0)>>1) {
				p.byte = i
			}
		}
		message := d.Message
		if old != "" {
			message = strings.ReplaceAll(message, fresh, old)
		}
		for name, pos := range positions {
			if len(pos) != 0 && name != pos[0].file && (strings.HasSuffix(name, ".tfvars.json") || strings.HasSuffix(name, ".tftest.json")) {
				message = strings.ReplaceAll(message, name, pos[0].file)
			}
		}
		return metaFinding{d.Code, d.Severity, d.Certainty, message, p}
	}
}

func (in metaInput) String() string {
	var s strings.Builder
	for i, files := range []metaTree{in.base, in.head} {
		for _, name := range slices.Sorted(maps.Keys(files)) {
			fmt.Fprintf(&s, "--- %s%s\n%s\n", []string{"base/", ""}[i], name, strings.TrimSpace(files[name]))
		}
	}
	return strings.TrimSpace(s.String())
}

func metaKey(in metaInput, rel metaRelation, kind string) string {
	normalize := func(files metaTree) metaTree {
		out := maps.Clone(files)
		for name, text := range out {
			if metaNative(name) {
				out[name] = string(hclwrite.Format([]byte(text)))
			}
		}
		return out
	}
	in.head, in.base = normalize(in.head), normalize(in.base)
	return fmt.Sprintf("%s/%s/%x", rel.name, kind, sha256.Sum256([]byte(in.String())))
}

func (r *metaRun) shrink(in metaInput, rel metaRelation, kind string) metaInput {
	keeps := func(x metaInput) bool { return metaFind(r.compare(x, rel), kind).kind != "" }
	for {
		changed := false
		for _, base := range []bool{false, true} {
			files := in.head
			if base {
				files = in.base
			}
			for _, name := range slices.Sorted(maps.Keys(files)) {
				text := files[name]
				mutate := func(replacement *string) bool {
					x, next := in, maps.Clone(files)
					if replacement == nil {
						delete(next, name)
					} else {
						next[name] = *replacement
					}
					if base {
						x.base = next
					} else {
						x.head = next
					}
					if keeps(x) {
						in, files = x, next
						return true
					}
					return false
				}
				if mutate(nil) {
					changed = true
					continue
				}
				b := metaParse(name, text)
				if b == nil {
					continue
				}
				var spans []hcl.Range
				metaWalk(b, func(a *hclsyntax.Attribute, _ *hclsyntax.Block) { spans = append(spans, a.SrcRange) }, func(b *hclsyntax.Block) { spans = append(spans, b.Range()) })
				slices.SortFunc(spans, func(a, b hcl.Range) int {
					return cmp.Or(cmp.Compare(b.End.Byte-b.Start.Byte, a.End.Byte-a.Start.Byte), cmp.Compare(a.Start.Byte, b.Start.Byte))
				})
				for _, s := range spans {
					a, b := s.Start.Byte, s.End.Byte
					line := strings.LastIndexByte(text[:a], '\n') + 1
					if end := strings.IndexByte(text[b:], '\n'); end >= 0 && strings.TrimSpace(text[line:a]) == "" && strings.TrimSpace(text[b:b+end]) == "" {
						a, b = line, b+end+1
					}
					next := text[:a] + text[b:]
					if metaParse(name, next) != nil && mutate(&next) {
						changed = true
						break
					}
				}
			}
		}
		if !changed {
			break
		}
	}
	// Canonicalize incidental boundaries and output labels only if the same check still fails.
	joined := metaLayout(in.head, "join", metaRewrite{files: metaTree{}, pos: map[string][]metaPos{}}).files
	for _, name := range slices.Sorted(maps.Keys(joined)) {
		if path.Base(name) == "meta_join.tf" {
			joined[path.Join(path.Dir(name), "main.tf")] = joined[name]
			delete(joined, name)
		}
	}
	candidate := in
	candidate.head = joined
	if !maps.Equal(joined, in.head) && keeps(candidate) {
		in = candidate
	}
	for _, name := range slices.Sorted(maps.Keys(in.head)) {
		text := in.head[name]
		if b := metaParse(name, text); b != nil {
			for _, block := range b.Blocks {
				if block.Type != "output" || len(block.Labels) != 1 || block.Labels[0] == "result" {
					continue
				}
				s := block.LabelRanges[0]
				candidate = in
				candidate.head = maps.Clone(in.head)
				candidate.head[name] = text[:s.Start.Byte] + `"result"` + text[s.End.Byte:]
				if keeps(candidate) {
					in = candidate
					break // Offsets in b belong to the old source.
				}
			}
		}
	}
	return in
}
