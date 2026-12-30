package analysis

import (
	"crypto/sha256"
	"reflect"
	"strings"
	"testing"
)

func TestIncompleteCacheEntry(t *testing.T) {
	o := snapshot(t, `output "x" {value=var.absent}`)
	want := check(t, o)
	src := o.Files["main.tf"]
	o.Cache = &SyntaxCache{entries: map[string]parsed{"main.tf": {hash: sha256.Sum256(src), size: len(src)}}, bytes: len(src)}
	if got := check(t, o); !reflect.DeepEqual(want, got) {
		t.Fatal("incomplete entry hid a diagnostic")
	}
}

func TestDeepExpressionAndExpansionLimit(t *testing.T) {
	o := snapshot(t, "locals { deep = "+strings.Repeat("(", 512)+"1"+strings.Repeat(")", 512)+"}\n"+`
resource "example" "huge" { count = 1000000000 }
module "missing" { source = "./missing" }
output "independent" { value = var.absent }
`)
	o.Cache = new(SyntaxCache)
	found := map[string]string{}
	for _, d := range check(t, o).Diagnostics {
		found[d.Code] = d.Severity
	}
	if found["TFCK_LIMIT"] != "deferred" || found["TFCK_MODULE"] != "deferred" || found["TFCK_REFERENCE"] != "error" {
		t.Fatal(found)
	}
}

func TestEmptyInstancesStillCheckDeclarations(t *testing.T) {
	for _, expansion := range []string{"count=0", "for_each={}", "for_each=toset([])"} {
		opt := snapshot(t, `resource "example" "empty" {
 `+expansion+`
 first=try(var.missing, null)
 second=can(local.missing)
 third=data.demo.missing.value
 fourth=module.missing.value
 valid=[for var in []: var.missing]
}`)
		report := check(t, opt)
		if report.Errors != 4 || len(report.Diagnostics) != 4 {
			t.Fatalf("%s: %+v", expansion, report.Diagnostics)
		}
	}
}
