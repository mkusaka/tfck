package builtin

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

var samples = []string{
	`cidrhost("010.001.002.003/024",1)`, `cidrhost("2001:db8::/064",-1)`, `cidrnetmask("001.2.3.4/16")`,
	`cidrsubnet("10.0.1.192/26",2,-3)`, `cidrsubnet("2001:db8::/32",3,-1)`, `can(cidrsubnet("10.0.0.0/24",2,-4))`,
	`can(cidrhost("10.2.3./24",1))`, `can(cidrhost("10.2.3.04/+24",1))`, `can(cidrhost("10.2.3.0256/24",1))`,
	`cidrhost("::ffff:192.000.002.001/120",1)`, `cidrhost("::ffff:192.0.2.1/120",-256)`,
	`cidrsubnet("::ffff:192.0.2.1/120",2,1)`, `cidrnetmask("::ffff:192.0.2.1/120")`,
	`can(cidrsubnets("::ffff:192.0.2.1/120",2))`, `cidrsubnets("10.0.0.0/24")`,
	`coalesce(false,true)`, `can(coalesce(1,true))`, `transpose({a=["z","z"],b=["z"]})`,
	`matchkeys(["a","b"],[null,2],[null])`, `matchkeys(["a","b"],[true,false],["true"])`,
	`lookup({x=1},"x",{})`, `lookup(tomap({x=1}),"x",null)`, `can(lookup(tomap({x=1}),"x","oops"))`,
	`sum(["1",2])`, `can(sum([1,null]))`, `one(toset([1,1]))`, `toset([{id=1},{id="1"}])`,
	`can(fileexists("."))`, `can(file("."))`, `fileexists("absent")`, `can(file("raw.bin"))`, `filebase64("raw.bin")`,
	`signum(-3)`, `can(signum(2.5))`, `fileset("absent","*")`, `fileset(".","/*.txt")`, `lookup({a=sensitive("x"),b=1},"b",2)`, `issensitive(lookup({a=sensitive("x"),b=1},"b",2))`, `issensitive(lookup({a=sensitive("x"),b=1},"a",2))`, `fileset("input.txt","*")`, `fileset("","*.txt")`, `can(fileset(".","["))`,
	`templatefile("only.tftpl",{name={a=1}})`, `templatefile("only.tftpl",{name=true})`,
	`can(templatefile("only.tftpl",{name=null}))`, `can(templatefile("only.tftpl",{"1bad"=2,name=1}))`,
	`templatestring(local.only,{name=true})`, `can(templatestring(local.only,{name={a=1}}))`,
	`can(templatestring(local.read,{}))`,
	`can(base64decode("/w=="))`, `base64decode("77+9")`, `can(textdecodebase64("77+9","UTF-8"))`,
	`uuidv5("6ba7b8109dad11d180b400c04fd430c8","n")`, `uuidv5("{6ba7b810-9dad-11d1-80b4-00c04fd430c8}","n")`,
	`uuidv5("urn:uuid:6ba7b810-9dad-11d1-80b4-00c04fd430c8","n")`, `can(uuidv5("6ba7b810-9dad11d180b400c04fd430c8","n"))`,
	`file("input.txt")`, `filebase64("input.txt")`, `filebase64sha256("input.txt")`, `filebase64sha512("input.txt")`,
	`fileexists("input.txt")`, `filemd5("input.txt")`, `fileset(".","*.txt")`, `filesha1("input.txt")`, `filesha256("input.txt")`, `filesha512("input.txt")`,
	`templatefile("input.txt",{name="there"})`, `templatestring(local.source,{name="world"})`, `element(["x","y"],3)`,
	`abs(-2)`,
	`basename("a/b.txt")`,
	`base64sha256("abc")`,
	`base64sha512("abc")`,
	`ceil(1.2)`,
	`chomp("abc\n")`,
	`chunklist([1,2,3],2)`,
	`coalescelist([],["a"])`,
	`compact(["a","","b"])`,
	`concat([1],[2])`,
	`contains(["a"],"a")`,
	`csvdecode("a,b\nx,y\n")`,
	`dirname("a/b.txt")`,
	`distinct([1,2,1])`,
	`ephemeralasnull(42)`,
	`flatten([[1,2],[3]])`,
	`floor(1.2)`,
	`format("%03d",2)`,
	`formatdate("YYYY","2020-01-01T00:00:00Z")`,
	`formatlist("%s",["a","b"])`,
	`indent(2,"a\nb")`,
	`join("-",["a","b"])`,
	`jsondecode(jsonencode({a=1}))`,
	`keys({a=1,b=2})`,
	`log(8,2)`,
	`lower("ABC")`,
	`max(1,2)`,
	`md5("abc")`,
	`merge({a=1},{b=2})`,
	`min(1,2)`,
	`parseint("FF",16)`,
	`pathexpand("a/b")`,
	`pow(2,3)`,
	`range(3)`,
	`regex("[0-9]+","abc123")`,
	`regexall("[a-z]","abc")`,
	`reverse([1,2])`,
	`setintersection(["a"],["a","b"])`,
	`setproduct(["a","b"],[1])`,
	`setsubtract(["a","b"],["b"])`,
	`setunion(["a"],["b"])`,
	`sha1("abc")`,
	`sha256("abc")`,
	`sha512("abc")`,
	`signum(-3)`,
	`slice(["a","b"],0,1)`,
	`sort(["b","a"])`,
	`split("-","a-b")`,
	`strrev("abc")`,
	`substr("abcd",1,2)`,
	`timeadd("2020-01-01T00:00:00Z","1h")`,
	`title("hello world")`,
	`trim("---abc---","-")`,
	`trimprefix("abc","a")`,
	`trimspace(" a ")`,
	`trimsuffix("abc","c")`,
	`upper("abc")`,
	`values({a=1,b=2})`,
	`yamldecode(yamlencode({a=true}))`,
	`zipmap(["a"],[1])`,
	`toset(["x", "y", "x"])`, `toset([1,"2"])`, `tolist(["y","x"])`, `tomap({a=1,b=2})`, `tonumber("42")`, `tobool("true")`, `tostring(2)`,
	`lookup({a=42},"a")`, `lookup({a=42},"b",0)`, `length({a=true})`, `length("é")`,
	`coalesce(null,"","ok")`, `one([])`, `one(toset([1]))`, `sum([3,4])`, `index(["a","b"],"b")`,
	`transpose({a=["b"],c=["b"]})`, `matchkeys([1,2],["a","b"],["a"])`, `anytrue([true,null])`, `alltrue([true,null])`,
	`startswith("abc","ab")`, `endswith("abc","bc")`, `strcontains("abc","b")`, `replace("a1b2","/[0-9]/","")`,
	`timecmp("2020-01-01T00:00:00Z","2021-01-01T00:00:00Z")`,
	`cidrhost("192.0.2.0/24",-2)`, `cidrnetmask("192.0.2.0/24")`, `cidrsubnet("2001:db8::/32",16,3)`,
	`cidrsubnets("10.0.0.0/8",8,4,6)`, `uuidv5("dns","example.org")`, `base64gzip("hello")`, `base64gzip("")`, `base64gzip("こんにちは")`,
	`base64gzip(join("",[for i in range(600):sha512(tostring(i))]))`,
	`base64decode(base64encode("é"))`, `textdecodebase64(textencodebase64("hello","UTF-16LE"),"UTF-16LE")`, `urlencode("a b?")`,
	`try({a=1}.b, 42)`, `can({a=1}.b)`, `issensitive(sensitive("abc"))`, `nonsensitive(sensitive(42))`,
	`can(bcrypt("example",32))`, `can(bcrypt("example",4.2))`, `can(bcrypt("example",4,4))`,
	`can(bcrypt(format("%073d",1),4))`, `can(rsadecrypt("!","example"))`, `can(rsadecrypt("dGVzdA==","example"))`,
	`{for k,v in tomap({a={n=1},b={n=2}}): k=>v.n}`, `convert("2",number)`,
}

func TestTerraformDifferential(t *testing.T) {
	bin := os.Getenv("TFCK_TERRAFORM")
	if bin == "" {
		t.Skip("set TFCK_TERRAFORM to the Terraform executable")
	}
	dir := sampleDir(t)
	want := oracleBatch(t, bin, dir, samples)
	ctx := sampleContext(dir)
	t.Run("runtime", func(t *testing.T) {
		// Do not compare or print paths, salts, timestamps or random IDs.
		runtime := oracleBatch(t, bin, dir, []string{
			`length(timestamp())`, `length(uuid())`, `length(bcrypt("example",4))`, `basename(abspath("example"))`,
		})
		if !reflect.DeepEqual(runtime, []any{float64(20), float64(36), float64(60), "example"}) {
			t.Error("unexpected runtime value shape")
		}
		// plantimestamp is unavailable at the console prompt. Exercise it
		// via a provider-free local in an isolated, in-memory plan.
		if err := os.WriteFile(filepath.Join(dir, "clock.tf"), []byte("locals { clock = plantimestamp() }\n"), 0600); err != nil {
			t.Fatal(err)
		}
		plan := oracleBatch(t, bin, dir, []string{`length(local.clock)`}, "-plan")
		if plan[0] != float64(20) {
			t.Error("unexpected plan timestamp shape")
		}
		checkRuntimeOnly(t)
	})
	for i, sample := range samples {
		x, d := hclsyntax.ParseExpression([]byte("jsonencode("+sample+")"), "case.tf", hcl.InitialPos)
		if d.HasErrors() {
			t.Errorf("%s: %s", sample, d.Error())
			continue
		}
		v, d := x.Value(ctx)
		var got any
		if d.HasErrors() || !v.IsKnown() || json.Unmarshal([]byte(v.AsString()), &got) != nil {
			t.Errorf("%s: no result, diagnostics %s", sample, d.Error())
			continue
		}
		if !reflect.DeepEqual(got, want[i]) {
			t.Errorf("%s: different value from Terraform", sample)
		}
	}
}

const sampleTemplate = "Hello ${name}"

func sampleDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"input.txt":  sampleTemplate,
		"raw.bin":    "\xff",
		"only.tftpl": "${name}",
		"main.tf": `locals {
  source = "Hello $${name}"
  only = "$${name}"
  read = "$${file(\"input.txt\")}"
}`,
	} {
		if e := os.WriteFile(dir+"/"+name, []byte(body), 0600); e != nil {
			t.Fatal(e)
		}
	}
	return dir
}

func sampleContext(dir string) *hcl.EvalContext {
	return &hcl.EvalContext{Functions: Functions(dir), Variables: map[string]cty.Value{"local": cty.ObjectVal(map[string]cty.Value{
		"source": cty.StringVal(sampleTemplate),
		"only":   cty.StringVal("${name}"),
		"read":   cty.StringVal(`${file("input.txt")}`),
	})}}
}

func evaluateSample(t *testing.T, ctx *hcl.EvalContext, sample string) {
	t.Helper()
	x, d := hclsyntax.ParseExpression([]byte(sample), "case.tf", hcl.InitialPos)
	if d.HasErrors() {
		t.Fatal(d.Error())
	}
	v, d := x.Value(ctx)
	if d.HasErrors() || !v.IsKnown() {
		t.Fatalf("%#v %s", v, d.Error())
	}
}

func oracleBatch(t *testing.T, bin, dir string, expressions []string, flags ...string) []any {
	t.Helper()
	want, err := oracle(t, bin, dir, expressions, flags...)
	if err != nil {
		t.Fatal(err)
	}
	return want
}

func oracle(t *testing.T, bin, dir string, expressions []string, flags ...string) ([]any, error) {
	cmd := exec.CommandContext(t.Context(), bin, append([]string{"console", "-no-color"}, flags...)...)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "CHECKPOINT_DISABLE=1", "PATH=" + os.Getenv("PATH")}
	cmd.Stdin = strings.NewReader("jsonencode([" + strings.Join(expressions, ",") + "])\n")
	b, err := cmd.Output()
	if err != nil {
		return nil, errors.New("Terraform console failed")
	}
	var encoded string
	var want []any
	if json.Unmarshal(b, &encoded) != nil || json.Unmarshal([]byte(encoded), &want) != nil || len(want) != len(expressions) {
		return nil, errors.New("unexpected oracle response")
	}
	return want, nil
}
