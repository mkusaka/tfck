package crosscheck

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	hjson "github.com/hashicorp/hcl/v2/json"
	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/lsp"
	"github.com/mkusaka/tfck/internal/pattern"
	"github.com/mkusaka/tfck/internal/selector"
)

func (r *crashRun) open() *lsp.Workspace {
	return lsp.OpenWorkspace(r.ctx, r.root, r.dirs, r.dirs, func(string) bool { return true })
}

// queries selects code in every way that the command line can.
func (r *crashRun) queries(n int) []lsp.Query {
	out := []lsp.Query{{All: true}}
	for _, text := range []string{"resource", "module", "variable", "[count]", "*"} {
		if s, err := selector.Parse(text); err == nil {
			out = append(out, lsp.Query{Selector: s})
		}
	}
	for _, text := range []string{"resource \"$T\" \"$N\" {\n $$$ \n}", "variable \"$N\" {\n $$$ \n}", "var.$N", "$K = $V", "module \"$N\" {\n source = $S\n}", "$F($$$A)"} {
		if p, err := pattern.Parse(text); err == nil {
			out = append(out, lsp.Query{Pattern: p})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(r.Files)) {
		p := filepath.Join(r.root, name)
		for _, at := range r.positions(r.Files[name], n) {
			out = append(out, lsp.Query{File: p, Line: at.Line + 1, Column: at.Character + 1})
		}
	}
	return out
}

// checkChanges looks at prepared edits: inside their files, apart, and what they
// say is there.
func (r *crashRun) checkChanges(what string, c lsp.Changes) {
	type span struct{ start, end int }
	seen, added := map[string][]span{}, map[string]bool{}
	for _, e := range c.Edits {
		name := filepath.Join(r.root, filepath.FromSlash(e.File))
		b, err := os.ReadFile(name)
		if err != nil {
			r.fail("bounds", what, "edit of a missing file %+v", e)
			continue
		}
		lines := strings.SplitAfter(string(b), "\n")
		if e.Line < 1 || e.Line > len(lines) {
			r.fail("bounds", what, "%+v in %q", e, b)
			continue
		}
		start := len(strings.Join(lines[:e.Line-1], ""))
		for range e.Column - 1 {
			_, size := utf8.DecodeRune(b[start:])
			start += size
		}
		if e.Column < 1 || !strings.HasPrefix(string(b[start:]), e.Old) {
			r.fail("bounds", what, "the old text of %+v is not at its place in %q", e, b)
		}
		s := span{start, start + len(e.Old)}
		for _, o := range seen[name] {
			if s == o && s.start < s.end {
				r.fail("duplicate", what+r.twice, "%+v in %q", c.Edits, b)
			} else if s.start < o.end && o.start < s.end {
				r.fail("overlap", what, "%+v in %q", c.Edits, b)
			}
		}
		seen[name] = append(seen[name], s)
		// Several texts can be inserted at one place, but not one text twice.
		if key := fmt.Sprint(name, s, e.New); s.start == s.end && added[key] {
			r.fail("duplicate", what+r.twice, "the same text is inserted twice by %+v in %q", c.Edits, b)
		} else {
			added[key] = true
		}
	}
}

func (r *crashRun) workspace() {
	queries := r.queries(2)
	render := func(w *lsp.Workspace, i int) string {
		q := queries[i]
		var out []any
		add := func(what string, v any, err error) {
			if c, ok := v.(lsp.Changes); ok && err == nil {
				r.checkChanges(what, c)
			}
			out = append(out, what, v, fmt.Sprint(err))
		}
		s, err := w.Select(q, i%2 == 0)
		add("Select", s, err)
		for name, text := range r.Files {
			s.Overlaps(filepath.Join(r.root, name), 1, 1, strings.Count(text, "\n")+1, 1)
		}
		c, err := w.Rename(q, []string{"$NAME_x", "$N_x", "x"}[i%3])
		add("Rename", c, err)
		c, err = w.Delete(q)
		add("Delete", c, err)
		if q.Pattern != nil {
			c, err = w.Rewrite(q, []string{"$N", "x = $V", "resource \"$T\" \"$N\" {}", "", "$$$A"}[i%5])
			add("Rewrite", c, err)
		}
		if q.File != "" {
			items, err := w.Complete(q, "", []string{"var.", "module.", "resource \"", "x = {", "\"${", "local.", "", "data \"ex_db\" \"x\" {", "é", "each."}[i%10], crashNoArguments)
			add("Complete", items, err)
		}
		b, err := json.Marshal(out)
		if err != nil {
			return err.Error()
		}
		return string(b)
	}
	w := r.open()
	var first []string
	for i := range queries {
		first = append(first, render(w, i))
	}
	// A workspace that has answered everything answers the same again.
	for _, i := range []int{0, r.rng.IntN(len(queries)), len(queries) - 1} {
		warm, cold := render(w, i), render(r.open(), i)
		if warm != first[i] {
			r.fail("cache", "workspace", "%+v\n%s", queries[i], crashDiff(first[i], warm))
		}
		if cold != first[i] {
			r.fail("determinism", "workspace", "%+v\n%s", queries[i], crashDiff(first[i], cold))
		}
	}
	if unused, again := w.Unused(), r.open().Unused(); fmt.Sprint(unused) != fmt.Sprint(again) {
		r.fail("determinism", "Unused", "%v, then %v", unused, again)
	}
	for _, dir := range append(slices.Clone(r.dirs), r.root) {
		for _, text := range []string{"", "var.", "resource \"ex_thing\" \"x\" {", "module.m."} {
			_, _ = w.Complete(lsp.Query{}, dir, text, crashNoArguments)
		}
	}
	// Moves that are only prepared.
	w = r.open()
	paths := append(slices.Clone(r.dirs), filepath.Join(r.root, "missing"))
	for name := range r.Files {
		paths = append(paths, filepath.Join(r.root, name))
	}
	slices.Sort(paths)
	for _, from := range paths {
		for _, to := range []string{from + "_next", filepath.Join(r.root, "a", "b", filepath.Base(from)), filepath.Join(from, "in"), r.root} {
			if c, err := w.Move(from, to); err == nil {
				r.checkChanges("Move", c)
			}
		}
	}
}

func crashNoArguments(string, map[string][]byte, string, []string, []string) []lsp.Argument {
	return nil
}

// state is what a check of the module says, without names.
func (r *crashRun) state(dir string) (findings []string, errors int) {
	report, err := analysis.Analyze(r.ctx, analysis.Options{Root: dir, Provider: r.schema, IgnoreEnvironment: true, Strict: true})
	if err != nil {
		return []string{err.Error()}, 1
	}
	for _, d := range report.Diagnostics {
		findings = append(findings, d.Severity+" "+d.Code)
	}
	slices.Sort(findings)
	return findings, report.Errors
}

// crashObjects lists the managed objects of a directory, and those that moved or
// removed blocks take care of.
func crashObjects(dir string) (objects, handled map[string]bool) {
	objects, handled = map[string]bool{}, map[string]bool{}
	schema := &hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{{Type: "resource", LabelNames: []string{"type", "name"}}, {Type: "module", LabelNames: []string{"name"}}, {Type: "moved"}, {Type: "removed"}}}
	files, _ := filepath.Glob(filepath.Join(dir, "*"))
	for _, name := range files {
		b, err := os.ReadFile(name)
		if err != nil || !crashConfig(name) {
			continue
		}
		var f *hcl.File
		if strings.HasSuffix(name, ".json") {
			f, _ = hjson.Parse(b, name)
		} else {
			f, _ = hclsyntax.ParseConfig(b, name, hcl.InitialPos)
		}
		if f == nil {
			continue
		}
		content, _, _ := f.Body.PartialContent(schema)
		for _, block := range content.Blocks {
			switch block.Type {
			case "resource":
				objects[strings.Join(block.Labels, ".")] = true
			case "module":
				objects["module."+block.Labels[0]] = true
			default:
				attrs, _ := block.Body.JustAttributes()
				if from := attrs["from"]; from != nil {
					handled[strings.Trim(string(from.Expr.Range().SliceBytes(b)), "\"${}")] = true
				}
			}
		}
	}
	return objects, handled
}

// after writes the changed files, which keys name below the root, and compares
// the result with the module as it was. Where kept, no object may go away
// without a moved block. shown describes the change, from and to a moved path.
func (r *crashRun) after(what, shown, from, to string, texts map[string]string, before []string, beforeErrors int, kept bool) {
	applied := filepath.Join(r.dir, "applied")
	crashWrite(applied, texts)
	for name, text := range texts {
		if (crashConfig(name) || strings.HasSuffix(name, ".tfvars")) && !crashParses(name, []byte(text)) {
			r.fail("parse", what, "%s\n%s:\n%s", shown, name, text)
			return
		}
	}
	found, errors := r.state(applied)
	if what == "Delete" {
		if errors > beforeErrors {
			r.fail("references", what, "findings %v, then %v\n%s", before, found, shown)
		}
		return
	}
	if !slices.Equal(before, found) {
		r.fail("references", what, "findings %v, then %v\n%s", before, found, shown)
	}
	original := filepath.Join(r.dir, "original")
	report, err := analysis.Analyze(r.ctx, analysis.Options{Root: applied, Base: original, Provider: r.schema})
	if err != nil {
		r.fail("destroyed", what, "%v", err)
		return
	}
	for _, d := range report.Diagnostics {
		if d.Code == "TFCK_UNMOVED" && kept {
			r.fail("destroyed", what, "%s\n%s", shown, d.Message)
		}
	}
	// The two revisions are also read without the comparison under test.
	for _, dir := range r.dirs {
		rel, _ := filepath.Rel(r.root, dir)
		now := filepath.ToSlash(rel)
		if rest, ok := strings.CutPrefix(now+"/", from+"/"); ok && from != "" {
			now = path.Join(to, rest)
		}
		was, _ := crashObjects(filepath.Join(original, rel))
		is, handled := crashObjects(filepath.Join(applied, filepath.FromSlash(now)))
		for object := range was {
			if !is[object] && !handled[object] && kept {
				r.fail("destroyed", what+" unmoved", "%s\n%s of %s is gone without a moved block", shown, object, rel)
			}
		}
	}
}

// write applies prepared changes as the command does, and checks the result.
func (r *crashRun) write(what string, c lsp.Changes, before []string, errors int, kept bool) {
	defer crashWrite(r.root, r.Files)
	shown, _ := json.Marshal(c)
	if err := c.Write(); err != nil {
		r.fail("bounds", what, "cannot apply: %v %s", err, shown)
		return
	}
	texts := map[string]string{}
	_ = filepath.WalkDir(r.root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(r.root, p)
		b, _ := os.ReadFile(p)
		texts[filepath.ToSlash(rel)] = string(b)
		return nil
	})
	r.after(what, string(shown), c.From, c.To, texts, before, errors, kept)
}

// A crashTarget is one declaration: the place for the command line, and the
// place of its name for the editor.
type crashTarget struct {
	name  string // Of the file.
	query lsp.Query
	at    crashPos
	word  string
}

func crashTargets(root, name, src string) (out []crashTarget) {
	lines := strings.Split(src, "\n")
	add := func(line, column, nameLine, nameByte int) {
		text := lines[nameLine-1]
		end := nameByte
		for end < len(text) && (text[end] == '_' || text[end] == '-' || text[end] >= '0' && text[end] <= '9' || text[end]|32 >= 'a' && text[end]|32 <= 'z') {
			end++
		}
		if end > nameByte {
			out = append(out, crashTarget{name, lsp.Query{File: filepath.Join(root, name), Line: line, Column: column},
				crashPos{nameLine - 1, len(utf16.Encode([]rune(text[:nameByte])))}, text[nameByte:end]})
		}
	}
	if strings.HasSuffix(name, ".tf.json") {
		for i, line := range lines {
			if last := strings.LastIndexByte(line, '"'); last > 0 && (strings.HasSuffix(line, "{") || strings.HasSuffix(line, "[")) {
				first := strings.LastIndexByte(line[:last], '"')
				add(i+1, last, i+1, first+1)
			}
		}
		return out
	}
	f, _ := hclsyntax.ParseConfig([]byte(src), name, hcl.InitialPos)
	if !strings.HasSuffix(name, ".tf") || f == nil {
		return nil
	}
	for _, b := range f.Body.(*hclsyntax.Body).Blocks {
		if b.Type == "locals" {
			for _, a := range b.Body.Attributes {
				add(a.NameRange.Start.Line, 1, a.NameRange.Start.Line, a.NameRange.Start.Column-1)
			}
		} else if n := len(b.LabelRanges); n > 0 {
			label := b.LabelRanges[n-1]
			add(b.TypeRange.Start.Line, 1, label.Start.Line, label.Start.Column)
		}
	}
	slices.SortFunc(out, func(a, b crashTarget) int { return cmp.Or(a.at.Line-b.at.Line, a.at.Character-b.at.Character) })
	return out
}

// editorRename asks the editor to rename, and returns the files with the edits.
func (r *crashRun) editorRename(t crashTarget) (string, map[string]string) {
	var messages []map[string]any
	messages = append(messages, map[string]any{"id": 1, "method": "initialize", "params": map[string]any{"rootUri": crashURI(r.root)}})
	for _, name := range slices.Sorted(maps.Keys(r.Files)) {
		if crashConfig(name) || strings.Contains(name, ".tfvars") || strings.HasSuffix(name, ".tftest.hcl") {
			messages = append(messages, map[string]any{"method": "textDocument/didOpen", "params": map[string]any{"textDocument": map[string]any{"uri": crashURI(filepath.Join(r.root, name)), "version": 1, "text": r.Files[name]}}})
		}
	}
	messages = append(messages, map[string]any{"id": 2, "method": "textDocument/rename", "params": map[string]any{"textDocument": map[string]any{"uri": crashURI(filepath.Join(r.root, t.name))}, "position": map[string]any{"line": t.at.Line, "character": t.at.Character}, "newName": t.word + "_x"}})
	answer := r.session(messages)[2]
	var edit struct {
		Changes map[string][]struct {
			Range   struct{ Start, End crashPos }
			NewText string
		}
	}
	if json.Unmarshal(answer, &edit) != nil || len(edit.Changes) == 0 {
		return "", nil
	}
	texts := maps.Clone(r.Files)
	for name, text := range r.Files {
		changes := edit.Changes[crashURI(filepath.Join(r.root, name))]
		offset := func(p crashPos) int {
			at := 0
			for range p.Line {
				at += strings.IndexByte(text[at:], '\n') + 1
			}
			for units := 0; units < p.Character && at < len(text); {
				c, size := utf8.DecodeRuneInString(text[at:])
				at, units = at+size, units+max(1, utf16.RuneLen(c))
			}
			return at
		}
		// The last edit first; edits at one place keep their order.
		slices.Reverse(changes)
		slices.SortStableFunc(changes, func(a, b struct {
			Range   struct{ Start, End crashPos }
			NewText string
		}) int {
			return cmp.Or(b.Range.Start.Line-a.Range.Start.Line, b.Range.Start.Character-a.Range.Start.Character)
		})
		for _, c := range changes {
			from, to := offset(c.Range.Start), offset(c.Range.End)
			if from > to || to > len(texts[name]) {
				return "", nil // Reported with the ranges of the session.
			}
			texts[name] = texts[name][:from] + c.NewText + texts[name][to:]
		}
	}
	return string(answer), texts
}

// edit applies renames, moves and deletions to an intact module.
func (r *crashRun) edit() {
	before, errors := r.state(r.root)
	if errors > 0 || len(r.dirs) == 0 || slices.Contains(before, "deferred TFCK_MODULE") {
		return
	}
	for name, text := range r.Files {
		if (crashConfig(name) || strings.Contains(name, ".tf")) && !crashParses(name, []byte(text)) {
			return
		}
	}
	crashWrite(filepath.Join(r.dir, "original"), r.Files)
	// One declaration at a time.
	var targets []crashTarget
	for _, name := range slices.Sorted(maps.Keys(r.Files)) {
		targets = append(targets, crashTargets(r.root, name, r.Files[name])...)
	}
	r.rng.Shuffle(len(targets), func(i, j int) { targets[i], targets[j] = targets[j], targets[i] })
	limit := 3
	if r.Only != "" {
		limit = 30
	}
	for i, t := range targets[:min(limit, len(targets))] {
		q := t.query
		if c, err := r.open().Rename(q, "$NAME_x"); err == nil && len(c.Edits) > 0 {
			r.write("Rename", c, before, errors, true)
		}
		if shown, texts := r.editorRename(t); texts != nil {
			r.after("editorRename", shown, "", "", texts, before, errors, true)
		}
		if i%2 == 0 || r.Only != "" {
			if c, err := r.open().Delete(q); err == nil && len(c.Edits) > 0 {
				r.write("Delete", c, before, errors, false)
			}
		}
	}
	if c, err := r.open().Rename(lsp.Query{All: true}, "$NAME_x"); err == nil && len(c.Edits) > 0 {
		r.write("Rename", c, before, errors, true)
	}
	// Directories move anywhere; files stay in their directory.
	var moves [][2]string
	for _, d := range r.dirs {
		if d != r.root {
			moves = append(moves, [2]string{d, d + "_next"}, [2]string{d, filepath.Join(r.root, "a", "b", "next")})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(r.Files)) {
		for _, ext := range []string{".tf", ".tf.json"} {
			if strings.HasSuffix(name, ext) && !strings.HasSuffix(name, "override"+ext) {
				moves = append(moves, [2]string{filepath.Join(r.root, name), filepath.Join(r.root, path.Dir(name), "zz_moved"+ext)})
			}
		}
	}
	r.rng.Shuffle(len(moves), func(i, j int) { moves[i], moves[j] = moves[j], moves[i] })
	for _, m := range moves[:min(limit, len(moves))] {
		if c, err := r.open().Move(m[0], m[1]); err == nil {
			r.write("Move", c, before, errors, true)
		}
	}
}
