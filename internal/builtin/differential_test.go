package builtin

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

var samples = []string{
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
	// Run in a fresh fixture directory. The oracle never sees a user's configuration.
	cmd := exec.CommandContext(t.Context(), bin, "console", "-no-color")
	cmd.Dir = sampleDir(t)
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
	ctx := sampleContext(cmd.Dir)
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
		if sample == `base64gzip("hello")` {
			t.Run("base64gzip_wire", func(t *testing.T) { checkGzipWire(t, got, want[i]) })
			continue
		}
		if !reflect.DeepEqual(got, want[i]) {
			t.Errorf("%s: got %v, want %v", sample, got, want[i])
		}
	}
}

const sampleTemplate = "Hello ${name}"

func sampleDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{"input.txt": sampleTemplate, "main.tf": `locals { source="Hello $${name}" }`} {
		if e := os.WriteFile(dir+"/"+name, []byte(body), 0600); e != nil {
			t.Fatal(e)
		}
	}
	return dir
}

func sampleContext(dir string) *hcl.EvalContext {
	return &hcl.EvalContext{Functions: Functions(dir), Variables: map[string]cty.Value{"local": cty.ObjectVal(map[string]cty.Value{"source": cty.StringVal(sampleTemplate)})}}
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

// The same payload may use different valid DEFLATE blocks across Go releases.
// Compare exact uncompressed bytes and keep the encoded discrepancy visible.
func checkGzipWire(t *testing.T, actual, oracle any) {
	t.Helper()
	decode := func(encoded any) []byte {
		t.Helper()
		text, ok := encoded.(string)
		if !ok {
			t.Fatal("expected a base64 string")
		}
		data, err := base64.StdEncoding.Strict().DecodeString(text)
		if err != nil {
			t.Fatal(err)
		}
		r, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		payload, err := io.ReadAll(io.LimitReader(r, 6))
		if err != nil {
			t.Fatal(err)
		}
		return payload
	}
	got, want := decode(actual), decode(oracle)
	if !bytes.Equal(got, want) || string(want) != "hello" {
		t.Fatal("gzip payload mismatch")
	}
	if actual != oracle {
		t.Logf("base64gzip wire bytes differ for the hello fixture: tfck=%s terraform=%s", actual, oracle)
	}
}
