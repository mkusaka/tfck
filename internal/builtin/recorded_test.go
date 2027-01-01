package builtin

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// Results of Terraform 1.15.0 console as JSON. An empty result means an error.
var recorded = []struct{ expr, want string }{
	{`uuidv5("(6ba7b810-9dad-11d1-80b4-00c04fd430c8)","x")`, `"05b16a01-46c6-56dd-bd6e-c6dfb4a1427a"`},
	{`cidrsubnets("0.0.0.0/0",8,8)`, ""},
	{`cidrsubnets("::/0",1)`, ""},
	{`cidrsubnets("fd00::/8",8,8)`, `["fd00::/16","fd01::/16"]`},
	{`cidrsubnet("::/0",8,1)`, `"100::/8"`},
	{`cidrsubnets("0.0.0.0/0")`, `[]`},
	{`cidrsubnet("10.0.0.0/24",1.5,0)`, ""},
	{`cidrsubnets("10.0.0.0/24",-1)`, ""},
	{`cidrsubnets("10.0.0.0/24",1.5)`, ""},
	{`cidrsubnets("::ffff:10.0.0.0/120",1)`, ""},
	{`length(tolist(["a","b"]))`, `2`},
	{`length(toset(["a","a"]))`, `1`},
	{`length([1,2,3])`, `3`},
	{`length({a=1})`, `1`},
	{`length("äb")`, `2`},
	{`length(1)`, ""},
	{`coalesce(null,"","b","c")`, `"b"`},
	{`coalesce(1,"b")`, `"1"`},
	{`coalesce([],["a"])`, `[]`},
	{`coalesce("","")`, ""},
	{`coalesce(null,1)`, `1`},
	{`sum([1,2,3])`, `6`},
	{`sum(tolist([2,3]))`, `5`},
	{`sum(toset([2,3]))`, `5`},
	{`sum(["a"])`, ""},
	{`sum(1)`, ""},
	{`sum("a")`, ""},
	{`sum({a=1})`, ""},
	{`sum([null])`, ""},
	{`index(["a","b"],"b")`, `1`},
	{`index(tolist(["a","b"]),"b")`, `1`},
	{`index(["a","b"],"z")`, ""},
	{`index(toset(["a"]),"a")`, ""},
	{`index({a="b"},"b")`, ""},
	{`alltrue([true,true])`, `true`},
	{`alltrue([true,false])`, `false`},
	{`alltrue([])`, `true`},
	{`alltrue([null])`, `false`},
	{`anytrue([false,false])`, `false`},
	{`anytrue([null,true])`, `true`},
	{`anytrue([])`, `false`},
	{`lookup(tomap({a=1}),"a",5)`, `1`},
	{`lookup(tomap({a=1}),"z",5)`, `5`},
	{`lookup(tomap({a=1}),"a")`, `1`},
	{`lookup(tomap({a=1}),"z")`, ""},
	{`lookup(tomap({a=1}),"z","oops")`, ""},
	{`lookup({a=1},"z",5)`, `5`},
	{`lookup({a=1},"z",5,6)`, ""},
	{`issensitive(lookup(sensitive({a="1"}),"a"))`, `true`},
	{`issensitive(lookup(tomap({a="1"}),sensitive("a")))`, `true`},
	{`issensitive(lookup(tomap({a="1"}),"z",sensitive("d")))`, `true`},
	{`issensitive(lookup({a="1",b=sensitive("2")},"a"))`, `false`},
	{`transpose({a=["x","y"],b=["y"]})`, `{"x":["a"],"y":["a","b"]}`},
	{`transpose({a=[]})`, `{}`},
	{`transpose({})`, `{}`},
	{`transpose({a=null})`, ""},
	{`transpose({a=[null]})`, ""},
	{`matchkeys(["a","b","c"],[1,2,3],[3,1])`, `["a","c"]`},
	{`matchkeys(["a","b"],[1,2],["2"])`, `["b"]`},
	{`matchkeys(["a","b"],[1,2],[])`, `[]`},
	{`matchkeys(["a","b"],[1,2],[9])`, `[]`},
	{`matchkeys([],[],["a"])`, `[]`},
	{`matchkeys(["a","b"],[1],[1])`, ""},
	{`matchkeys(["a"],["k"],[{x=1}])`, ""},
	{`coalesce("","b")`, `"b"`},
	{`md5("abc")`, `"900150983cd24fb0d6963f7d28e17f72"`},
	{`sha1("abc")`, `"a9993e364706816aba3e25717850c26c9cd0d89d"`},
	{`sha256("abc")`, `"ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"`},
	{`sha512("abc")`, `"ddaf35a193617abacc417349ae20413112e6fa4e89a97ea20a9eeee64b55d39a2192992a274fc1a836ba3c23a3feebbd454d4423643ce80e2a9ac94fa54ca49f"`},
	{`base64sha256("abc")`, `"ungWv48Bz+pBQUDeXa4iI7ADYaOWF3qctBD/YfIAFa0="`},
	{`base64sha512("abc")`, `"3a81oZNherrMQXNJriBBMRLm+k6JqX6iCp7u5ktV05ohkpkqJ0/BqDa6PCOj/uu9RU1EI2Q86A4qmslPpUyknw=="`},
	{`base64encode("abc")`, `"YWJj"`},
	{`base64decode("YWJj")`, `"abc"`},
	{`base64decode("!!")`, ""},
	{`base64decode("/w==")`, ""},
	{`textencodebase64("hé","UTF-8")`, `"aMOp"`},
	{`textencodebase64("hi","UTF-16LE")`, `"aABpAA=="`},
	{`textencodebase64("é","US-ASCII")`, ""},
	{`textencodebase64("a","nope")`, ""},
	{`textencodebase64("a","UTF-7")`, ""},
	{`textencodebase64("a","SCSU")`, ""},
	{`textdecodebase64("aABpAA==","UTF-16LE")`, `"hi"`},
	{`textdecodebase64("!!","UTF-8")`, ""},
	{`textdecodebase64("/w==","UTF-8")`, ""},
	{`textdecodebase64("YQ==","nope")`, ""},
	{`textdecodebase64("YQ==","SCSU")`, ""},
	{`uuidv5("dns","www.example.com")`, `"2ed6657d-e927-568b-95e1-2665a8aea6a2"`},
	{`uuidv5("url","x")`, `"4cd605e7-afa2-5360-b5b9-c5e9fb5c76f4"`},
	{`uuidv5("oid","x")`, `"8558d34a-d3c6-5881-a6e3-bf8f3e6110ea"`},
	{`uuidv5("x500","x")`, `"456e503f-63e3-56c1-b807-4cd79bf8cc22"`},
	{`uuidv5("6BA7B810-9DAD-11D1-80B4-00C04FD430C8","x")`, `"05b16a01-46c6-56dd-bd6e-c6dfb4a1427a"`},
	{`uuidv5("URN:UUID:6ba7b810-9dad-11d1-80b4-00c04fd430c8","x")`, `"05b16a01-46c6-56dd-bd6e-c6dfb4a1427a"`},
	{`uuidv5("abc:uuid:6ba7b810-9dad-11d1-80b4-00c04fd430c8","x")`, ""},
	{`uuidv5("6ba7b810_9dad-11d1-80b4-00c04fd430c8","x")`, ""},
	{`uuidv5("6ba7b810-9dad_11d1-80b4-00c04fd430c8","x")`, ""},
	{`uuidv5("6ba7b810-9dad-11d1_80b4-00c04fd430c8","x")`, ""},
	{`uuidv5("6ba7b810-9dad-11d1-80b4_00c04fd430c8","x")`, ""},
	{`uuidv5("6ba7b810-9dad-11d1-80b4-00c04fd430cg","x")`, ""},
	{`uuidv5("6ba7b8109dad11d180b400c04fd430","x")`, ""},
	{`cidrhost("192.0.2.0/24",255)`, `"192.0.2.255"`},
	{`cidrhost("192.0.2.0/24",256)`, ""},
	{`cidrhost("192.0.2.0/24",-256)`, `"192.0.2.0"`},
	{`cidrhost("192.0.2.0/24",-257)`, ""},
	{`cidrhost("192.0.2.0/24",1.5)`, ""},
	{`cidrsubnet("10.0.0.0/24",0,0)`, `"10.0.0.0/24"`},
	{`cidrsubnet("10.0.0.0/24",1.5,0)`, ""},
	{`cidrsubnet("10.0.0.0/24",1,0.5)`, ""},
	{`cidrsubnet("10.0.0.0/24",1,2)`, ""},
	{`cidrsubnet("10.0.0.0/24",8,255)`, `"10.0.0.255/32"`},
	{`cidrsubnet("10.0.0.0/24",9,0)`, ""},
	{`cidrsubnet("::/0",33,1)`, `"0:0:8000::/33"`},
	{`cidrsubnet("::ffff:0:0/96",0,0)`, `"0.0.0.0/0"`},
	{`cidrsubnet("::ffff:10.0.0.0/104",8,1)`, `"10.1.0.0/16"`},
	{`cidrsubnet("::ffff:0:0/80",16,65535)`, `"0.0.0.0/0"`},
	{`cidrsubnets("10.0.0.0/16",8,4,8)`, `["10.0.0.0/24","10.0.16.0/20","10.0.32.0/24"]`},
	{`cidrsubnets("10.0.0.0/24",1,1)`, `["10.0.0.0/25","10.0.0.128/25"]`},
	{`cidrsubnets("10.0.0.0/24",1,1,1)`, ""},
	{`cidrsubnets("10.0.0.0/24",0)`, ""},
	{`cidrsubnets("10.0.0.0/24",9)`, ""},
	{`cidrsubnets("::/0",33)`, ""},
	{`cidrnetmask("10.0.0.0")`, ""},
	{`templatefile("nested.tftpl",{})`, `"Hello ${name}"`},
	{`templatefile("scoped.tftpl",{})`, `"d6a4fa4d2ed1bec8a5d7cfa0266c4bde"`},
	{`templatefile("recurse.tftpl",{})`, ""},
	{`templatefile("rstring.tftpl",{})`, ""},
	{`templatefile("only.tftpl",tomap({name="m"}))`, `"m"`},
	{`templatefile("only.tftpl",["x"])`, ""},
	{`templatefile("raw.bin",{})`, ""},
	{`templatestring(local.only,tomap({name="m"}))`, `"m"`},
	{`uuidv5("urn:uuid:6ba7b8109dad11d180b400c04fd430c8","x")`, ""},
	{`uuidv5("{6ba7b810-9dad-11d1-80b4-00c04fd430c8}x","x")`, ""},
	{`uuidv5("6ba7b810-9dad-11d1-80b4--00c04fd430c8","x")`, ""},
	{`uuidv5("6ba7b81-09dad-11d1-80b4-00c04fd430c8","x")`, ""},
	{`uuidv5("6ba7b810-9da-d11d1-80b4-00c04fd430c8","x")`, ""},
	{`uuidv5("6ba7b810-9dad-11d-180b4-00c04fd430c8","x")`, ""},
	{`uuidv5("6ba7b810-9dad-11d1-80b-400c04fd430c8","x")`, ""},
	{`cidrsubnets("10.0.0.0/24",-1)`, ""},
	{`cidrsubnets("::ffff:192.0.2.1/120",2)`, ""},
	{`cidrsubnets("2001:db8::/32",32)`, `["2001:db8::/64"]`},
	{`cidrsubnet("2001:db8::/96",8,1)`, `"2001:db8::100:0/104"`},
	{`cidrsubnets("2001:db8::/96",8)`, `["2001:db8::/104"]`},
	{`templatefile("bad.tftpl",{})`, ""},
	{`cidrsubnet("10.0.0.0/24",2,-4)`, ""},
	{`templatefile("raw.tftpl",[])`, ""},
}

func TestRecordedResults(t *testing.T) {
	dir := sampleDir(t)
	for name, body := range map[string]string{
		"bad.tftpl":     "a\xff",
		"raw.tftpl":     "plain",
		"nested.tftpl":  `${file("input.txt")}`,
		"scoped.tftpl":  `${core::filemd5("only.tftpl")}`,
		"recurse.tftpl": `${templatefile("nested.tftpl",{})}`,
		"rstring.tftpl": `${templatestring("a",{})}`,
	} {
		if err := os.WriteFile(dir+"/"+name, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := sampleContext(dir)
	for _, tc := range recorded {
		got, err := evalJSON(t, ctx, tc.expr)
		if tc.want == "" {
			if err == "" || err == unknownResult {
				t.Errorf("%s = %v, want an error", tc.expr, got)
			}
			continue
		}
		var want any
		if e := json.Unmarshal([]byte(tc.want), &want); e != nil {
			t.Fatal(e)
		}
		if err != "" || !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v %s, want %s", tc.expr, got, err, tc.want)
		}
	}
}

const unknownResult = "unknown result"

// evalJSON returns the known result of an expression, or the diagnostics.
func evalJSON(t *testing.T, ctx *hcl.EvalContext, expr string) (any, string) {
	t.Helper()
	x, d := hclsyntax.ParseExpression([]byte("jsonencode("+expr+")"), "case.tf", hcl.InitialPos)
	if d.HasErrors() {
		t.Fatal(d.Error())
	}
	v, d := x.Value(ctx)
	if d.HasErrors() {
		return nil, d.Error()
	}
	v, _ = v.UnmarkDeep()
	var got any
	if !v.IsKnown() || v.Type() != cty.String || json.Unmarshal([]byte(v.AsString()), &got) != nil {
		return nil, unknownResult
	}
	return got, ""
}
