package analysis

import (
	"fmt"
	"math/rand/v2"
	"testing"

	version "github.com/hashicorp/go-version"
)

func TestSatisfiableVersions(t *testing.T) {
	for _, tc := range []struct {
		want bool
		reqs []string
	}{
		{true, []string{"~> 5.0", ">= 5.40"}},
		{true, []string{"> 5.0.0", "< 5.0.2"}},
		{true, []string{"< 2.0"}},
		{true, []string{">= 1.0, != 1.0.0, != 1.0.1", "< 1.1"}},
		{true, []string{"5.1.2", "~> 5.1"}},
		{true, []string{"6.0.0-beta1", ">= 6.0"}},
		{false, []string{"~> 5.0", ">= 6.0"}},
		{false, []string{"5.1.2", "5.1.3"}},
		{false, []string{"> 0.0.9223372036854775807", "< 0.0.0"}},
		{false, []string{"> 5.0.0", "< 5.0.1"}},
		{false, []string{">= 5.0, < 5.0.2, != 5.0.0", "!= 5.0.1"}},
		{false, []string{"~> 4.67", ">= 5.0", ">= 1.0"}},
	} {
		var reqs []versionRequirement
		for _, text := range tc.reqs {
			c, err := version.NewConstraint(text)
			if err != nil {
				t.Fatal(err)
			}
			reqs = append(reqs, versionRequirement{text: text, constraints: c})
		}
		if got := satisfiable(reqs); got != tc.want {
			t.Errorf("%q: got %v", tc.reqs, got)
		}
	}
}

func TestProviderVersions(t *testing.T) {
	config := func(constraint string) []byte {
		return []byte(`terraform {
  required_providers {
    sample = {
      source  = "example/sample"
      version = "` + constraint + `"
    }
  }
}
`)
	}
	lock := func(v string) []byte {
		return []byte("provider \"registry.terraform.io/example/sample\" {\n  version = \"" + v + "\"\n}\n")
	}
	for _, tc := range []struct {
		name, root, child, locked string
		files                     []string
	}{
		{"compatible", "~> 5.0", ">= 5.4", "", nil},
		{"conflict", "~> 5.0", ">= 6.0", "", []string{"child/main.tf"}},
		{"lock fits", "~> 5.0", ">= 5.4", "5.9.0", nil},
		{"lock too old for the child", "~> 5.0", ">= 5.4", "5.1.0", []string{"child/main.tf"}},
		{"lock too new for the root", "~> 5.0", ">= 5.4", "6.1.0", []string{"main.tf"}},
		{"locked prerelease", "~> 5.0", ">= 5.4", "6.0.0-beta1", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt := snapshot(t, string(config(tc.root))+"module \"a\" { source = \"./child\" }\nmodule \"b\" {\n  source = \"./child\"\n  count = 2\n}\n")
			opt.Files["child/main.tf"] = config(tc.child)
			if tc.locked != "" {
				opt.Files[".terraform.lock.hcl"] = lock(tc.locked)
			}
			r := check(t, opt)
			if len(r.Diagnostics) != len(tc.files) {
				t.Fatal(r.Diagnostics)
			}
			for i, file := range tc.files {
				if d := r.Diagnostics[i]; d.Code != "TFCK_VERSION" || d.Severity != "error" || d.Range.File != file || d.Expected == "" || d.Actual == "" {
					t.Fatal(d)
				}
			}
		})
	}
}

// Constraints over versions 0..3.0..3.0..3 have a solution inside the grid
// extended by the patch releases that exclusions and strict bounds can need.
func TestSatisfiableProperty(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	operators := []string{"=", "!=", ">", ">=", "<", "<=", "~>"}
	for range 5000 {
		var reqs []versionRequirement
		for range 1 + r.IntN(4) {
			text := fmt.Sprintf("%s %d.%d.%d", operators[r.IntN(len(operators))], r.IntN(4), r.IntN(4), r.IntN(4))
			c, err := version.NewConstraint(text)
			if err != nil {
				t.Fatal(err)
			}
			reqs = append(reqs, versionRequirement{text: text, constraints: c})
		}
		want := false
		for i := 0; i < 5*5*9 && !want; i++ {
			v := version.Must(version.NewVersion(fmt.Sprintf("%d.%d.%d", i/45, i/9%5, i%9)))
			want = true
			for _, req := range reqs {
				want = want && req.constraints.Check(v)
			}
		}
		if got := satisfiable(reqs); got != want {
			t.Fatalf("%v: got %v, want %v", reqs, got, want)
		}
	}
}
