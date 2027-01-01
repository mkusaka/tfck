package docsearch

import (
	"reflect"
	"testing"
)

func TestMentions(t *testing.T) {
	index := load(t, map[string]string{"a.md": "# Root\n\nAn A-1 code.\nSecond line.\n\nNot A-12 or XA-1.\n\n- item\n- with A-1\n\n| A-1 | row |\n| B-2 | row |\n\n## A-1 as a title\n\nNothing.\n\n## Child\n\nEnds with A-1\n"}, "a.md")
	want := []Mention{{"a", "An A-1 code.\nSecond line.\n- with A-1\n| A-1 | row |"}, {"a/child", "Ends with A-1"}}
	if got := index.Mentions("A-1"); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := index.Mentions("A"); got != nil {
		t.Errorf("part of a word: %q", got)
	}
}
