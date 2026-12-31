package analysis

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

// A provider replaces an explicit null in an optional computed argument.
func TestExplicitNullComputedResult(t *testing.T) {
	opt := snapshot(t, `resource "example_item" "item" {
  name    = null
  comment = null
  details = [{ id = null, note = null }]
}
resource "example_item" "copy" {
  title = example_item.item.name
}
output "name" { value = "x-${example_item.item.name}" }
output "id" { value = "x-${example_item.item.details[0].id}" }
`)
	const schema = `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/example":{"resource_schemas":{"example_item":{"block":{"attributes":{"name":{"type":"string","optional":true,"computed":true},"comment":{"type":"string","optional":true},"title":{"type":"string","required":true},"details":{"nested_type":{"nesting_mode":"list","attributes":{"id":{"type":"string","optional":true,"computed":true},"note":{"type":"string","optional":true}}},"optional":true}}}}}}}}`
	path := filepath.Join(opt.Root, "schema.json")
	if err := os.WriteFile(path, []byte(schema), 0600); err != nil {
		t.Fatal(err)
	}
	var err error
	if opt.Provider, err = provider.Load(path, ""); err != nil {
		t.Fatal(err)
	}
	r := check(t, opt)
	if len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "TFCK-V002" || r.Diagnostics[0].Address != "example_item.item" {
		t.Fatal(r.Diagnostics) // Only the omitted title of the first item is wrong.
	}
	for query, known := range map[string]bool{"example_item.item.comment": true, "example_item.item.details[0].note": true, "example_item.item.name": false, "example_item.item.details[0].id": false} {
		opt.Query = query
		if r := check(t, opt); r.Answer == nil || r.Answer.Known != known {
			t.Fatal(query, r.Answer)
		}
	}
}
