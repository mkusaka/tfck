package analysis

import (
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

func TestLanguageLifecyclePaths(t *testing.T) {
	reg, err := provider.Load("testdata/language_paths_schema.json", "")
	if err != nil {
		t.Fatal(err)
	}
	opt := Options{Root: languageTree(t, map[string]string{"main.tf": "resource \"ex_db\" \"a\" {\n  lifecycle {\n    ignore_changes = [disk[\"k\"], disk[\"0\"].kind, disk[0].kind, disk[0].nope, tags[\"a\"], \"name\", \"nope\"]\n  }\n}\nresource \"ex_db\" \"b\" {\n  lifecycle {\n    replace_triggered_by = [\n      ex_db.a.name,\n      ex_db.a.disk[0].kind,\n      ex_db.a.disk[0].nope,\n      ex_db.a.tags[\"k\"],\n      ex_db.a.tags[var.k],\n      ex_db.a.disk[var.n].nope,\n      ex_db.a[0].nope,\n      ex_db.a.name.nope,\n      resource.ex_db.a.nope,\n      ex_db.a[count.index],\n      ex_db.a[each.key].name,\n      data.ex_db.d.nope,\n      ex_db.zz.name,\n      local.x,\n      self.name,\n      ex_db,\n      each.value,\n    ]\n  }\n}\ndata \"ex_db\" \"d\" {}\nvariable \"k\" { type = string }\nvariable \"n\" { type = number }\n"}), Provider: reg}
	languageCompare(t, check(t, opt), []string{
		"TFCK_LIFECYCLE_PATH 11 replace_triggered_by path does not exist in the resource schema",
		"TFCK_LIFECYCLE_PATH 13 replace_triggered_by requires a resource reference, optionally indexed by count.index or each.key",
		"TFCK_LIFECYCLE_PATH 14 replace_triggered_by requires a resource reference, optionally indexed by count.index or each.key",
		"TFCK_LIFECYCLE_PATH 15 replace_triggered_by path does not exist in the resource schema",
		"TFCK_LIFECYCLE_PATH 16 replace_triggered_by path does not exist in the resource schema",
		"TFCK_LIFECYCLE_PATH 17 replace_triggered_by path does not exist in the resource schema",
		"TFCK_LIFECYCLE_PATH 20 replace_triggered_by path does not exist in the resource schema",
		"TFCK_LIFECYCLE_PATH 22 replace_triggered_by requires a resource reference, optionally indexed by count.index or each.key",
		"TFCK_LIFECYCLE_PATH 23 replace_triggered_by requires a resource reference, optionally indexed by count.index or each.key",
		"TFCK_LIFECYCLE_PATH 24 replace_triggered_by requires a resource reference, optionally indexed by count.index or each.key",
		"TFCK_LIFECYCLE_PATH 25 replace_triggered_by requires a resource reference, optionally indexed by count.index or each.key",
		"TFCK_LIFECYCLE_PATH 3 ignore_changes path does not exist in the resource schema",
		"TFCK_LIFECYCLE_PATH 3 ignore_changes path does not exist in the resource schema",
		"TFCK_LIFECYCLE_PATH 3 ignore_changes uses a text index on a list, so this path never matches",
		"TFCK_REFERENCE 21 Undeclared reference ex_db.zz. Terraform reports it only in the plan.",
	})
}
