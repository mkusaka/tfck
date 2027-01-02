package analysis

import "testing"

// Terraform rejects the argument, whether or not there are blocks with its name.
func TestArgumentBesideBlocks(t *testing.T) {
	for source, want := range map[string]int{
		"ingress { cidr = \"a\" }":                               0,
		"ingress { cidr = \"a\" }\n  ingress = { cidr = \"b\" }": 1,
		"ingress = { cidr = \"b\" }":                             1,
	} {
		opt := snapshot(t, "resource \"fixture_rules\" \"a\" {\n  "+source+"\n}\n")
		opt.Provider = dynamicSchema(t)
		got := 0
		for _, d := range check(t, opt).Diagnostics {
			if d.Code == "TFCK-V001" && d.Severity == "error" && d.Range.Line >= 2 {
				got++
			}
		}
		if got != want {
			t.Errorf("%s: %d findings, want %d", source, got, want)
		}
	}
}
