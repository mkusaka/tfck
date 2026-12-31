package selector

import (
	"strings"
	"testing"
)

type node struct {
	kinds, name string
	fields      map[string]string
	unused      bool
	parent      *node
	children    []*node
}

func (n *node) Is(kind string) bool { return strings.Contains(" "+n.kinds+" ", " "+kind+" ") }
func (n *node) Name() string        { return n.name }
func (n *node) Unused() bool        { return n.unused }
func (n *node) Field(path string) (string, bool) {
	v, ok := n.fields[path]
	return v, ok
}
func (n *node) Parent() Node {
	if n.parent == nil {
		return nil
	}
	return n.parent
}
func (n *node) Children() (out []Node) {
	for _, c := range n.children {
		out = append(out, c)
	}
	return out
}

func fixture() []*node {
	web := &node{kinds: "resource aws_instance", name: "web", fields: map[string]string{"size": "3", "tags.env": "prod", "@file": "main.tf"}}
	disk := &node{kinds: "disk", parent: web, fields: map[string]string{"gb": "20"}}
	inner := &node{kinds: "retry", parent: disk, fields: map[string]string{"max": "5"}}
	web.children, disk.children = []*node{disk}, []*node{inner}
	return []*node{web, disk, inner, {kinds: "variable", name: "a-b", unused: true, fields: map[string]string{"type": "string", "text": `say "hi"`}}}
}

func TestSelectors(t *testing.T) {
	for query, want := range map[string]string{
		"*":                              "web disk retry a-b",
		"resource":                       "web",
		"aws_instance#web":               "web",
		"#a-b":                           "a-b",
		"variable, disk":                 "disk a-b",
		"resource > disk":                "disk",
		"resource disk":                  "disk",
		"resource>retry":                 "",
		"resource retry":                 "retry",
		"resource > disk > retry":        "retry",
		"[size]":                         "web",
		"*[size=3][tags.env='prod']":     "web",
		`[ tags.env ^= "pr" ]`:           "web",
		"[tags.env$=od]":                 "web",
		"[tags.env*=ro]":                 "web",
		"[tags.env=/^P/i]":               "web",
		"[tags.env!=/^P/]":               "web disk retry a-b",
		"disk[gb>=20], disk[gb<20]":      "disk",
		"[size>2.5]":                     "web",
		"[type>2]":                       "",
		"[@file=main.tf]":                "web",
		"variable:not([description])":    "a-b",
		"resource:has(retry[max=5])":     "web",
		"disk:has(disk)":                 "",
		":is(variable, disk):not([gb])":  "a-b",
		"variable:unused":                "a-b",
		`[text="say \"hi\""]`:            "a-b",
		"resource:not(:has(disk)), #a-b": "a-b",
	} {
		s, err := Parse(query)
		if err != nil {
			t.Errorf("%s: %v", query, err)
			continue
		}
		var got []string
		for _, n := range fixture() {
			if s.Match(n) {
				name := n.name
				if name == "" {
					name = n.kinds
				}
				got = append(got, name)
			}
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s: got %q, want %q", query, got, want)
		}
	}
}

func TestInvalidSelectors(t *testing.T) {
	for _, query := range []string{"", "a,", "a >", "[", "[a", "[a=]", "[a=\"b]", "[a=/b]", "[a=/(/]", "[a>b]", ":first", ":not", ":not(a", "a)", "a + b", "#", "[@]", "[a.]", "[a^=/b/]", strings.Repeat(":not(", 40)} {
		if _, err := Parse(query); err == nil {
			t.Errorf("accepted %q", query)
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add(`resource > a[b.c^="x"]:not(:has(d)), *`)
	f.Fuzz(func(t *testing.T, query string) {
		if s, err := Parse(query); err == nil {
			for _, n := range fixture() {
				s.Match(n)
			}
		}
	})
}
