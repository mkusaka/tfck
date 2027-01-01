package analysis

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLanguageReadRules(t *testing.T) {
	root := languageTree(t, map[string]string{
		".tfck.hcl":          "rules {\n  TFCK_UNUSED = \"off\"\n}\n",
		"repo/.git/HEAD":     "",
		"repo/a/b/keep":      "",
		"repo/own/.tfck.hcl": "rules {\n  TFCK_EXTRA = \"warn\"\n  TFCK_UNTYPED = \"error\"\n}\n",
		"repo/own/deep/keep": "",
		"plain/a/keep":       "",
		"broken/.tfck.hcl/x": "",
	})
	for _, tc := range []struct {
		dir  string
		want map[string]string
		fail bool
	}{
		{dir: "repo/a/b"}, // The search ends at the repository.
		{dir: "plain/a", want: map[string]string{"TFCK_UNUSED": "off"}},
		{dir: "repo/own/deep", want: map[string]string{"TFCK_EXTRA": "warning", "TFCK_UNTYPED": "error"}},
		{dir: "broken", fail: true},
	} {
		got, err := ReadRules(filepath.Join(root, filepath.FromSlash(tc.dir)))
		if !maps.Equal(got, tc.want) || (err != nil) != tc.fail {
			t.Errorf("%s: %v, %v", tc.dir, got, err)
		}
	}
	for src, want := range map[string]string{
		"rules {":                                  ".tfck.hcl:1: ",
		"\nother = 1\n":                            ".tfck.hcl:2: ",
		"rules {\n  nested {}\n}\n":                ".tfck.hcl:2: ",
		"rules {\n  TFCK_NOPE = \"off\"\n}\n":      ".tfck.hcl:2: unknown rule TFCK_NOPE",
		"rules {\n  TFCK_EVAL = \"off\"\n}\n":      ".tfck.hcl:2: unknown rule TFCK_EVAL",
		"rules {\n  TFCK_EXTRA = \"warning\"\n}\n": ".tfck.hcl:2: TFCK_EXTRA must be",
		"rules {\n  TFCK_EXTRA = true\n}\n":        ".tfck.hcl:2: TFCK_EXTRA must be",
		"rules {\n  TFCK_EXTRA = null\n}\n":        ".tfck.hcl:2: TFCK_EXTRA must be",
		"rules {\n  TFCK_EXTRA = var.level\n}\n":   ".tfck.hcl:2: TFCK_EXTRA must be",
		"rules {\n TFCK_EXTRA = \"off\"\n}\nrules {\n TFCK_EXTRA = \"off\"\n}\n": ".tfck.hcl:5: duplicate rule TFCK_EXTRA",
	} {
		levels, err := parseRules([]byte(src))
		if levels != nil || err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%q: %v, %v", src, levels, err)
		}
	}
}

// Rule levels change severities and the counts, never the identifiers.
func TestLanguageRuleLevels(t *testing.T) {
	opt := snapshot(t, "variable \"a\" {}\nvariable \"b\" { type = number }\noutput \"o\" { value = [var.b + \"x\", local.nope] }\nresource \"nope_thing\" \"r\" {}\n")
	base := check(t, opt)
	counts := func(r Report) (errors, deferred int) {
		for _, d := range r.Diagnostics {
			switch d.Severity {
			case "error":
				errors++
			case "deferred":
				deferred++
			}
		}
		return errors, deferred
	}
	codes := map[string]bool{}
	for _, d := range base.Diagnostics {
		if d.Code != "TFCK_UNTYPED" { // "off" does not even run this check.
			codes[d.Code] = true
		}
	}
	if base.Errors == 0 || base.Deferred == 0 || len(codes) < 3 {
		t.Fatalf("too little to change: %+v", base.Diagnostics)
	}
	for _, code := range slices.Sorted(maps.Keys(codes)) {
		for _, level := range []string{"off", "warning", "error"} {
			opt.Rules = map[string]string{code: level}
			r := check(t, opt)
			errors, deferred := counts(r)
			if r.Errors != errors || r.Deferred != deferred || len(r.Diagnostics)+len(r.Suppressed) != len(base.Diagnostics) {
				t.Errorf("%s %s: %d errors, %d deferred, %+v", code, level, r.Errors, r.Deferred, r)
			}
			for _, d := range base.Diagnostics {
				if d.Code == "TFCK_UNTYPED" {
					continue
				}
				i := slices.IndexFunc(r.Diagnostics, func(x Diagnostic) bool { return x.ID == d.ID })
				hidden := slices.Contains(r.Suppressed, d.ID)
				if (i < 0) != hidden || hidden && (d.Code != code || level != "off") || d.Code != code && r.Diagnostics[i].Severity != d.Severity {
					t.Errorf("%s %s changed %s: %+v", code, level, d.Code, r)
				}
				if i >= 0 && d.Code == code && d.Severity != "deferred" && level != "off" && r.Diagnostics[i].Severity != level {
					t.Errorf("%s %s: severity %s", code, level, r.Diagnostics[i].Severity)
				}
			}
		}
	}
}
