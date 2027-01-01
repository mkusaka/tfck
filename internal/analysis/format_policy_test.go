package analysis

import "testing"

func TestFormatVerbs(t *testing.T) {
	for text, want := range map[string]int{"": 0, "a": 0, "%s": 1, "%s-%d": 2, "100%%": 0, "%%%s": 1, "%-5.2f|%+d|%#v|% x|%05d": 5, "%s%s": 2, "%9q": 1, "é%s": 1} {
		if got, ok := formatVerbs([]byte(text)); !ok || got != want {
			t.Errorf("%q: %d %v, want %d", text, got, ok, want)
		}
	}
	for _, text := range []string{"%", "%s %", "%[1]s", "%*d", "%-", "%#*d", "%+*d", "% *d", "%.*f", "%0*d", "%5*d", "%9*d"} {
		if got, ok := formatVerbs([]byte(text)); ok || got != 0 {
			t.Errorf("%q: %d %v", text, got, ok)
		}
	}
}
