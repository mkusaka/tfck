package analysis

import (
	"strings"
	"testing"
)

func TestContentWithoutEntries(t *testing.T) {
	for _, tc := range []struct{ name, each, content, want string }{
		{"argument name", "[]", "cidr = \"a\"\ncdir = 1", "TFCK-V001"},
		{"constant of another type", "{}", "cidr = []", "TFCK-V006"},
		{"missing argument", "[]", "", "TFCK-V002"},
		{"nested block", "[]", "cidr = \"a\"\nchild {\nother = \"b\"\n}", "TFCK-V002"},
		{"nested dynamic block", "[]", "cidr = \"a\"\ndynamic \"child\" {\nfor_each = ingress.value\ncontent {\ncdir = child.value\ncidr = child.key\n}\n}", "TFCK-V001"},
		{"block name", "[]", "cidr = \"a\"\nchld {}", "TFCK-V001"},
		{"entry values", "local.none[*]", "cidr = local.none.port", ""},
		{"correct", "[]", "cidr = ingress.value\nlimited_child {\ncidr = ingress.key\n}", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt := snapshot(t, "locals { none = null }\nresource \"fixture_rules\" \"test\" {\nrequired { cidr = \"a\" }\ndynamic \"ingress\" {\nfor_each = "+tc.each+"\ncontent {\n"+tc.content+"\n}\n}\n}\n")
			opt.Provider = dynamicSchema(t)
			var got []string
			for _, d := range check(t, opt).Diagnostics {
				if d.Severity != "warning" || d.Certainty != "possible" || !strings.Contains(d.Message, "once the collection") || d.Range.Line < 4 {
					t.Errorf("unexpected %+v", d)
				}
				got = append(got, d.Code)
			}
			if strings.Join(got, ",") != tc.want {
				t.Errorf("got %v, want %q", got, tc.want)
			}
		})
	}
}
