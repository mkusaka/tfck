package analysis

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	hcljson "github.com/hashicorp/hcl/v2/json"
	"github.com/zclconf/go-cty/cty"
)

func TestAddressKeys(t *testing.T) {
	at := hcl.Range{Filename: "main.tf", Start: hcl.Pos{Line: 1, Column: 8, Byte: 7}, End: hcl.Pos{Line: 1, Column: 9, Byte: 8}}
	for _, tc := range []struct {
		name string
		key  cty.Value
		want string
	}{
		{"max int64", cty.NumberIntVal(1<<63 - 1), "thing.x[9223372036854775807]."},
		{"wrong type", cty.True, ""},
		{"null", cty.NullVal(cty.String), ""},
		{"missing", cty.NilVal, ""},
		{"marked", cty.StringVal("private-test-key").Mark("sensitive"), ""},
		{"fraction", cty.NumberFloatVal(0.5), ""},
		{"negative", cty.NumberIntVal(-1), ""},
		{"number unknown", cty.UnknownVal(cty.Number), "thing.x[?]."},
		{"string unknown", cty.UnknownVal(cty.String), "thing.x[?]."},
		{"unknown type", cty.DynamicVal, "thing.x[?]."},
		{"escaped", cty.StringVal("a\"\n[]"), `thing.x["a\"\n[]"].`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, bad := parseStateAddress(hcl.Traversal{hcl.TraverseRoot{Name: "thing"}, hcl.TraverseAttr{Name: "x"}, hcl.TraverseIndex{Key: tc.key, SrcRange: at}})
			if tc.want == "" {
				if r != nil || bad == nil || *bad != at {
					t.Fatalf("invalid key: address=%v, range=%v", r, bad)
				}
			} else if bad != nil || r.identity() != tc.want {
				t.Fatalf("got %q (%v), want %q", r.identity(), bad, tc.want)
			}
			want := tc.key
			if tc.key != cty.NilVal {
				if !tc.key.IsKnown() || tc.key.IsMarked() {
					want = cty.DynamicVal
				}
				for _, scope := range []bindings{eachBindings(tc.key, cty.True), {"count": cty.ObjectVal(bindings{"index": tc.key})}} {
					if got := instanceKey(scope); !got.RawEquals(want) {
						t.Errorf("instance key %v, want %v", got, want)
					}
				}
			}
		})
	}
	for src, want := range map[string]string{
		"local.x": "", "resource.local.x": "local.x.", "module.m.local.x": "module.m.local.x.",
		"module": "", "thing": "", "data.thing": "", "thing[0].x": "", "module[0].thing.x": "",
		"module.m.ephemeral.thing.x": "module.m.ephemeral.thing.x.",
	} {
		tr, ds := hcl.AbsTraversalForExpr(block2Expr(t, src))
		if ds.HasErrors() {
			t.Fatal(ds)
		}
		got, bad := parseStateAddress(tr)
		if bad != nil || got.identity() != want {
			t.Errorf("%s: got %q (%v), want %q", src, got.identity(), bad, want)
		}
	}
}

func TestJSONAddressIndexRange(t *testing.T) {
	const src = `"module.child[each.key].example.r"`
	e, ds := hcljson.ParseExpression([]byte(src), "main.tf.json")
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	tr := (&module{}).addressTraversal(e, eachBindings(cty.NullVal(cty.String), cty.True))
	addr, bad := parseStateAddress(tr)
	start := strings.Index(src, "each.key")
	if addr != nil || bad == nil || bad.Start.Byte != start || bad.Start.Column != start+1 || bad.End.Byte != start+len("each.key") {
		t.Fatalf("expected an invalid key precisely at each.key, got %v (%v)", addr, bad)
	}
}

func TestAddressLookupOnlyReturnsObjects(t *testing.T) {
	opt := snapshot(t, `variable "n" { type = number }
locals { a = 0 }
output "status" { value = 0 }
resource "terraform_data" "r" {}
data "terraform_remote_state" "state" { backend = "local" }
ephemeral "sample_token" "entry" {}
action "sample_apply" "run" {}
`)
	s := &session{Options: opt.withShared(), rootDir: opt.Root, ctx: t.Context(), seen: map[string]bool{}, sources: map[string][]byte{}}
	m := s.newModule(nil, ".", "", nil)
	if err := m.read(); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{
		"var.n": false, "local.a": false, "output.status": false, "terraform_data.absent": false,
		"terraform_data.r": true, "data.terraform_remote_state.state": true, "ephemeral.sample_token.entry": true, "action.sample_apply.run": true,
	} {
		owner, found, uncertain := m.lookupAddress(stateAddress{{name, cty.NilVal}}, true, false)
		if want != (found != nil) || want != (owner == m) || uncertain {
			t.Errorf("%s: found=%t uncertain=%t", name, found != nil, uncertain)
		}
	}
}

func TestAddressCountBounds(t *testing.T) {
	const key = "terraform_data.r"
	opt := snapshot(t, `resource "terraform_data" "r" { count = 1 }`)
	s := &session{Options: opt.withShared(), rootDir: opt.Root, ctx: t.Context(), seen: map[string]bool{}, sources: map[string][]byte{}}
	m := s.newModule(nil, ".", "", nil)
	if err := m.read(); err != nil {
		t.Fatal(err)
	}
	d := m.items[key]
	for lo := range 4 {
		for hi := lo; hi <= 5; hi++ {
			if lo == hi {
				items := make([]cty.Value, lo)
				for i := range items {
					items[i] = cty.EmptyObjectVal
				}
				d.val = cty.TupleVal(items)
			} else {
				d.val = cty.UnknownVal(cty.List(cty.EmptyObject)).Refine().NotNull().CollectionLengthLowerBound(lo).CollectionLengthUpperBound(hi).NewValue()
			}
			for i := range 7 {
				all, any := true, false
				for n := lo; n <= hi; n++ {
					all, any = all && i < n, any || i < n
				}
				addr := stateAddress{{key, cty.NumberIntVal(int64(i))}}
				owner, found, unknown := m.lookupAddress(addr, false, false)
				if (found == d) != all || (owner == m) != all || unknown != (any && !all) {
					t.Errorf("for count in [%d, %d], index %d: found=%t, uncertain=%t", lo, hi, i, found != nil, unknown)
				}
			}
		}
	}
	for _, tc := range []struct {
		name   string
		shape  cty.Value
		index  cty.Value
		config bool
		whole  bool
		found  bool
		maybe  bool
	}{
		{"unknown shape", cty.DynamicVal, cty.NumberIntVal(1), false, false, false, true},
		{"not yet evaluated", cty.NilVal, cty.NumberIntVal(1), false, false, false, true},
		{"unknown key", cty.TupleVal([]cty.Value{cty.EmptyObjectVal}), cty.DynamicVal, false, false, false, true},
		{"all instances", cty.EmptyTupleVal, cty.NilVal, false, true, true, false},
		{"configured but uninstantiated", cty.EmptyTupleVal, cty.NumberIntVal(1), true, false, true, false},
		{"sensitive shape", cty.TupleVal([]cty.Value{cty.EmptyObjectVal}).Mark("sensitive"), cty.NumberIntVal(0), false, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d.val = tc.shape
			_, found, uncertain := m.lookupAddress(stateAddress{{key, tc.index}}, tc.config, tc.whole)
			if (found != nil) != tc.found || uncertain != tc.maybe {
				t.Fatalf("found=%t, uncertain=%t", found != nil, uncertain)
			}
		})
	}
}

func TestImportAddressKinds(t *testing.T) {
	const child = `resource "terraform_data" "present" {}`
	const main = `module "child" {
  source = "./child"
  count = 0
}
module "remote" { source = "example/sample/local" }
`
	for _, tc := range []struct{ target, code, message string }{
		{"module.child[0].terraform_data.present", "TFCK_IMPORT", "target instance does not exist"},
		{"module.child[0].terraform_data.missing", "TFCK_IMPORT", "target does not exist"},
		{"module.remote.terraform_data.missing", "TFCK_SCOPE", "module is unavailable"},
	} {
		t.Run(tc.target, func(t *testing.T) {
			root := languageTree(t, map[string]string{"main.tf": main + fmt.Sprintf("import {\n to = %s\n id = \"1\"\n}\n", tc.target), "child/main.tf": child})
			count := 0
			for _, d := range check(t, Options{Root: root}).Diagnostics {
				if d.Code == tc.code && strings.Contains(d.Message, tc.message) && d.Range.Line == 7 {
					count++
				} else if d.Code == "TFCK_IMPORT" || d.Code == "TFCK_EVAL" {
					t.Errorf("unexpected finding: %+v", d)
				}
			}
			if count != 1 {
				t.Fatalf("want one %s about %s, got %d", tc.code, tc.message, count)
			}
		})
	}
}
