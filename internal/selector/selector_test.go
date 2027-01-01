package selector

import (
	"fmt"
	"strconv"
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
		"disk ":                          "disk",
		" disk , retry ":                 "disk retry",
		"variable:not([gb] )":            "a-b",
		":matches(disk)":                 "disk",
		"[size!=3]":                      "disk retry a-b",
		"[missing=\"\"]":                 "",
		"[missing*=\"\"]":                "",
		`[tags.env=/^pr/]`:               "web",
		`[text=/say \/?"hi"/]`:           "a-b",
		strings.Repeat(":not([gb]), ", 40) + "disk":                                   "web disk retry a-b",
		strings.Repeat(":is(", maxDepth-1) + "disk" + strings.Repeat(")", maxDepth-1): "disk",
		"disk" + strings.Repeat(" ", 4092):                                            "disk",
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
	const early, number = "selector ends too early", " needs a number"
	at := func(r rune, n int) string { return fmt.Sprintf("unexpected %q at character %d of the selector", r, n) }
	for query, want := range map[string]string{
		"": early, "a,": early, "a >": early, "[": early, "[a": early, "[a=": early, "#": early, ":not": early, ":not(a": early,
		"[a=\"b": early, `[a="\`: early, "[a=/b": at('/', 4), `[a=/b\`: at('/', 4),
		"[a=]": at(']', 4), "[a>b]": ">" + number, "[a<=b]": "<=" + number,
		":first": at('f', 2), "a)": at(')', 2), "a + b": at('+', 3), "a*": at('*', 2), "é )": at(')', 3),
		"[@]": at(']', 3), "[a.]": at(']', 4), "[a!==b]": at('=', 5), "[a>=>1]": at('>', 5),
		"[a^=/b/]": at('/', 5), "[a=/b]": at('/', 4), "[a=/(/]": "invalid regular expression in the selector",
		strings.Repeat(":not(", 40): "selector is nested too deeply",
		strings.Repeat(":is(", maxDepth) + "a" + strings.Repeat(")", maxDepth): "selector is nested too deeply",
		strings.Repeat("a", 4097): "selector is too long",
	} {
		if _, err := Parse(query); err == nil || err.Error() != want {
			t.Errorf("%.40q: got %v, want %s", query, err, want)
		}
	}
}

func TestOrder(t *testing.T) {
	values := []string{"-2", "2.4", "2.5", "2.6", "10"}
	for op, holds := range map[string]func(float64) bool{
		">": func(v float64) bool { return v > 2.5 }, "<": func(v float64) bool { return v < 2.5 },
		">=": func(v float64) bool { return v >= 2.5 }, "<=": func(v float64) bool { return v <= 2.5 },
	} {
		s, err := Parse("[v" + op + "2.5]")
		if err != nil {
			t.Fatal(err)
		}
		for _, value := range values {
			v, _ := strconv.ParseFloat(value, 64)
			if got := s.Match(&node{fields: map[string]string{"v": value}}); got != holds(v) {
				t.Errorf("%s %s 2.5: got %v", value, op, got)
			}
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
