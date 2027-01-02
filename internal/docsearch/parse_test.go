package docsearch

import (
	"math"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func TestHeadings(t *testing.T) {
	for line, want := range map[string]struct {
		level int
		title string
	}{
		"# A\r\n": {1, "A"}, "   # A": {1, "A"}, "    # A": {}, "###### A": {6, "A"}, "####### A": {}, "#A": {}, "A": {}, "": {},
		"#\tA": {1, "A"}, "##": {2, ""}, "##\r\n": {2, ""}, "## A ##": {2, "A"}, "## A\t##": {2, "A"}, "## A#": {2, "A#"}, "## ##": {2, ""}, "## A # b": {2, "A # b"},
	} {
		level, title, ok := parseHeading(line)
		if level != want.level || title != want.title || ok != (want.level > 0) {
			t.Errorf("%q: got %d %q %v", line, level, title, ok)
		}
	}
}

// Each text has one line "out" that a fence must not hide, and "in" lines that it must.
func TestFences(t *testing.T) {
	for _, text := range []string{
		"```\nin\n```\nout",
		"~~~\nin\n~~~\nout",
		"   ```\nin\n   ```\nout",
		"    ```\nout",
		"``\nout",
		"``` a `` b\nout",
		"~~~ a ` b\nin\n~~~\nout",
		"````\nin\n```\nin\n`````\nout",
		"```\nin\n~~~\nin\n```\nout",
		"```\nin\n``` x\nin\n```  \nout",
		"```\nin\n    ```\nin\n```\nout",
	} {
		var fence fenceState
		for line := range strings.SplitSeq(text, "\n") {
			if hidden := fence.consume(line); hidden && line == "out" || !hidden && line == "in" {
				t.Errorf("%q: line %q hidden=%v", text, line, hidden)
			}
		}
	}
}

func TestDescription(t *testing.T) {
	long := strings.Repeat("é", 160)
	for body, want := range map[string]string{
		"<!-- desc: a\n  b -->\nProse.":     "a b",
		"<!-- desc: open\nProse.":           "",
		"\n<!-- note\nhidden -->\nProse.":   "Prose.",
		"<!-- a --> \nProse.":               "Prose.",
		"- item\ncontinued\n\nProse.":       "Prose.",
		"1. item\n\nProse.":                 "Prose.",
		"| a |\n\nProse.":                   "Prose.",
		"a | b\n--- | ---\nc | d\n\nProse.": "Prose.",
		"    code\n\nProse.":                "Prose.",
		"\tcode\n\nProse.":                  "Prose.",
		"```\ncode\n```\nProse\nmore\n\nNo": "Prose more",
		"Uses v1.2 now! Next.":              "Uses v1.2 now!",
		"Why? Because.":                     "Why?",
		"![i](x.png) <b>**A**</b> ~~`b`~~":  "i A b",
		long:                                long,
		long + "é":                          long[:159*2] + "…",
	} {
		if got := description(body); got != want {
			t.Errorf("%q: got %q, want %q", body, got, want)
		}
	}
}

func TestTokens(t *testing.T) {
	for text, want := range map[string]string{
		"TFCK_MOVED":                         "tfck_mov tfck mov",
		"pre-commit":                         "pre-commit pre commit",
		"getHTTPServer":                      "get http server",
		"a1Bc":                               "a1bc",
		"a`b HTTP A1b ABc":                   "a b http a1b a bc",
		"classes boxes sizes matches pushes": "class box siz match push",
		"worktrees references pass class":    "worktree reference pass class",
		"using used uses as is ring":         "using used use as is ring",
		"passes running":                     "pass runn",
	} {
		if got := strings.Join(tokenize(text), " "); got != want {
			t.Errorf("%q: got %q, want %q", text, got, want)
		}
	}
}

func TestOutline(t *testing.T) {
	const guide = "# G\n## A\n### B\n## C\ntext\n## D\n"
	index := load(t, map[string]string{"docs/guide.MD": guide, "readme.md": "# R"}, "docs/guide.MD", "readme.md")
	want := []Section{
		{ID: "guide", Title: "G", Markdown: guide},
		{ID: "guide/a", Title: "A", Depth: 1, Markdown: "## A\n### B\n"},
		{ID: "guide/b", Title: "B", Depth: 2, Markdown: "### B\n"},
		{ID: "guide/c", Title: "C", Depth: 1, Description: "text", Markdown: "## C\ntext\n"},
		{ID: "guide/d", Title: "D", Depth: 1, Markdown: "## D\n"},
		{ID: "readme", Title: "R", Markdown: "# R"},
	}
	for i := range want {
		want[i].File = "docs/guide.MD"
	}
	want[5].File = "readme.md"
	if !slices.Equal(index.Sections, want) {
		t.Errorf("got %+v", index.Sections)
	}
	if _, ok := index.Lookup("guide/e"); ok {
		t.Error("found a section that does not exist")
	}
	if all := index.All(); all != "<!-- file: docs/guide.MD -->\n"+guide+"<!-- file: readme.md -->\n# R" {
		t.Errorf("%q", all)
	}
}

func TestLoadErrors(t *testing.T) {
	fsys := fstest.MapFS{"none.md": {Data: []byte("text")}, "empty.md": {Data: []byte("##\n")}, "a.md": {Data: []byte("# A")}}
	for _, files := range [][]string{{"none.md"}, {"empty.md"}, {"missing.md"}, {"a.md", "a.md"}} {
		if _, err := Load(fsys, files...); err == nil {
			t.Errorf("%v: no error", files)
		}
	}
	index := load(t, nil)
	if got := index.Search("a", 1); got == nil || len(got) != 0 {
		t.Error(got)
	}
}

// Scores agree with BM25 computed directly from the term frequencies.
func TestScores(t *testing.T) {
	index := load(t, map[string]string{"z.md": "# Z\n## B\nkiwi kiwi plum\n## A\nkiwi kiwi plum\n## C\nplum, pear and a longer line of other words.\n"}, "z.md")
	var docs [][]string
	var total float64
	for _, s := range index.Sections {
		// The body of a section ends at the next heading.
		_, body, _ := strings.Cut(s.Markdown, "\n")
		body, _, _ = strings.Cut(body, "## ")
		var doc []string
		for range 3 {
			doc = append(doc, tokenize(s.Title)...)
		}
		for range 2 {
			doc = append(doc, tokenize(s.Description)...)
		}
		doc = append(doc, tokenize(body)...)
		docs = append(docs, doc)
		total += float64(len(doc))
	}
	count := func(doc []string, term string) (n float64) {
		for _, t := range doc {
			if t == term {
				n++
			}
		}
		return n
	}
	want := map[string]float64{}
	for i, doc := range docs {
		var score float64
		for _, term := range []string{"kiwi", "plum"} {
			var df float64
			for _, other := range docs {
				df += min(1, count(other, term))
			}
			tf := count(doc, term)
			idf := math.Log(1 + (float64(len(docs))-df+0.5)/(df+0.5))
			score += idf * tf * 2.2 / (tf + 1.2*(0.25+0.75*float64(len(doc))/(total/float64(len(docs)))))
		}
		if score > 0 {
			want[index.Sections[i].ID] = math.Round(score*1000) / 1000
		}
	}
	got := index.Search("plum kiwi", 10)
	var ids []string
	for _, r := range got {
		ids = append(ids, r.ID)
		if r.Score != want[r.ID] {
			t.Errorf("%s: score %v, want %v", r.ID, r.Score, want[r.ID])
		}
	}
	// Equal scores are ordered by ID.
	if !slices.Equal(ids, []string{"z/a", "z/b", "z/c"}) {
		t.Error(ids)
	}
	if got := index.Search("plum kiwi", 2); len(got) != 2 || got[1].ID != "z/b" {
		t.Error(got)
	}
	for _, limit := range []int{0, -1} {
		if got := index.Search("kiwi", limit); got == nil || len(got) != 0 {
			t.Error(limit, got)
		}
	}
}

func TestSynonyms(t *testing.T) {
	index := load(t, nil)
	for query, want := range map[string]string{
		"pull request": "pr pull request",
		"request":      "request",
		"ignore":       "ignore suppress suppression",
		"zeta alpha":   "alpha zeta",
	} {
		got := index.queryTerms(query)
		expected := strings.Fields(want)
		slices.Sort(expected)
		if !slices.Equal(got, expected) {
			t.Errorf("%q: got %q, want %q", query, got, expected)
		}
	}
}

// Scores add up in the order of the terms, which must not follow that of a map.
func TestTermsAreSorted(t *testing.T) {
	terms := new(Index).queryTerms("nine eight seven six five four three two one zero")
	if len(terms) != 10 || !slices.IsSorted(terms) {
		t.Fatal(terms)
	}
}

func TestSuggest(t *testing.T) {
	index := load(t, map[string]string{"a.md": "# A\n## Xa\n## Xb\n## Xc\n## Xd\nkiwi\n"}, "a.md")
	for id, want := range map[string][]string{"a/x": {"a/xa", "a/xb", "a/xc"}, "kiwi": {"a/xd"}, "nothing": {}} {
		if got := index.Suggest(id); !slices.Equal(got, want) {
			t.Errorf("%s: got %v", id, got)
		}
	}
}
