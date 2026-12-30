package builtin

import (
	"encoding/json"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

var samples = []string{
	`toset(["x", "y", "x"])`, `toset([1,"2"])`, `tolist(["y","x"])`, `tomap({a=1,b=2})`, `tonumber("42")`, `tobool("true")`, `tostring(2)`,
	`lookup({a=42},"a")`, `lookup({a=42},"b",0)`, `length({a=true})`, `length("é")`,
	`coalesce(null,"","ok")`, `one([])`, `one(toset([1]))`, `sum([3,4])`, `index(["a","b"],"b")`,
	`transpose({a=["b"],c=["b"]})`, `matchkeys([1,2],["a","b"],["a"])`, `anytrue([true,null])`, `alltrue([true,null])`,
	`startswith("abc","ab")`, `endswith("abc","bc")`, `strcontains("abc","b")`, `replace("a1b2","/[0-9]/","")`,
	`timecmp("2020-01-01T00:00:00Z","2021-01-01T00:00:00Z")`,
	`cidrhost("192.0.2.0/24",-2)`, `cidrnetmask("192.0.2.0/24")`, `cidrsubnet("2001:db8::/32",16,3)`,
	`cidrsubnets("10.0.0.0/8",8,4,6)`, `uuidv5("dns","example.org")`, `base64gzip("hello")`,
	`base64decode(base64encode("é"))`, `textdecodebase64(textencodebase64("hello","UTF-16LE"),"UTF-16LE")`, `urlencode("a b?")`,
	`try({a=1}.b, 42)`, `can({a=1}.b)`, `issensitive(sensitive("abc"))`, `nonsensitive(sensitive(42))`,
	`{for k,v in tomap({a={n=1},b={n=2}}): k=>v.n}`, `convert("2",number)`,
}

func TestTerraformDifferential(t *testing.T) {
	bin := os.Getenv("TFCK_TERRAFORM")
	if bin == "" {
		t.Skip("set TFCK_TERRAFORM to the Terraform executable")
	}
	// Run in a new empty directory. The oracle never sees a user's configuration.
	cmd := exec.Command(bin, "console", "-no-color")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"HOME=" + cmd.Dir, "CHECKPOINT_DISABLE=1", "PATH=" + os.Getenv("PATH")}
	cmd.Stdin = strings.NewReader("jsonencode([" + strings.Join(samples, ",") + "])\n")
	b, e := cmd.Output()
	if e != nil {
		if exit, ok := e.(*exec.ExitError); ok {
			t.Log(string(exit.Stderr))
		}
		t.Fatal(e)
	}
	var encoded string
	var want []any
	if json.Unmarshal(b, &encoded) != nil || json.Unmarshal([]byte(encoded), &want) != nil || len(want) != len(samples) {
		t.Fatal("unexpected oracle response")
	}
	ctx := &hcl.EvalContext{Functions: Functions("")}
	for i, sample := range samples {
		x, d := hclsyntax.ParseExpression([]byte("jsonencode("+sample+")"), "case.tf", hcl.InitialPos)
		if d.HasErrors() {
			t.Errorf("%s: %s", sample, d.Error())
			continue
		}
		v, d := x.Value(ctx)
		var got any
		if d.HasErrors() || !v.IsKnown() || json.Unmarshal([]byte(v.AsString()), &got) != nil || !reflect.DeepEqual(got, want[i]) {
			t.Errorf("%s: got %v, want %v, diagnostics %s", sample, got, want[i], d.Error())
		}
	}
}

func evaluateSample(t *testing.T, sample string) {
	t.Helper()
	x, d := hclsyntax.ParseExpression([]byte(sample), "case.tf", hcl.InitialPos)
	if d.HasErrors() {
		t.Fatal(d.Error())
	}
	v, d := x.Value(&hcl.EvalContext{Functions: Functions("")})
	if d.HasErrors() || !v.IsKnown() {
		t.Fatalf("%#v %s", v, d.Error())
	}
}
