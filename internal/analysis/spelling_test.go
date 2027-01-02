package analysis

import (
	"strings"
	"testing"
)

func TestSpelling(t *testing.T) {
	const module = `variable "rules" {
  type    = any
  default = []
}
variable "typed" {
  type = list(object({ projection_type = string, projection_typ = optional(string) }))
}
resource "terraform_data" "a" {
  input = [for r in var.rules : r]
  dynamic "rule" {
    for_each = var.rules
    content {
      other           = rule.value.projection_type
      hash            = rule.value.hash_key
      again           = rule.value["hash_key"]
      BODY
    }
  }
}
`
	for _, tc := range []struct{ name, body, want string }{
		{"swapped", `projection_type = rule.value.projectino_type`, "projectino_type: projection_type"},
		{"missing letter", `projection_type = rule.value.projecton_type`, "projecton_type: projection_type"},
		{"added letter", `projection_type = rule.value.projectiion_type`, "projectiion_type: projection_type"},
		{"wrong letter", `projection_type = rule.value.projektion_type`, "projektion_type: projection_type"},
		{"behind try", `projection_type = try(rule.value.projectino_type, null)`, "projectino_type: projection_type"},
		{"lookup", `projection_type = lookup(rule.value, "projectino_type", null)`, "projectino_type: projection_type"},
		{"like another attribute", `attribute = rule.value.hsah_key`, "hsah_key: hash_key"},
		{"renamed iterator", "dynamic \"part\" {\n iterator = it\n for_each = rule.value.parts\n content { region_name = it.value.regoin_name }\n }", "regoin_name: region_name"},
		{"two letters", `projection_type = rule.value.projctn_type`, ""},
		{"plural", `subnet_ids = rule.value.subnet_id`, ""},
		{"past", `enable = rule.value.enabled`, ""},
		{"number", `region = rule.value.region2`, ""},
		{"underscore", `user_name = rule.value.username`, ""},
		{"short", `kind = rule.value.kid`, ""},
		{"spelled in a comment as well", "# A hsah_key is the key of a hsah.\n attribute = rule.value.hsah_key", ""},
		{"typed", "}\n}\ndynamic \"typed\" {\n for_each = var.typed\n content {\n projection_type = typed.value.projection_typ", ""},
	} {
		var got []string
		for _, d := range check(t, Options{Root: t.TempDir(), Files: map[string][]byte{"main.tf": []byte(strings.Replace(module, "BODY", tc.body, 1))}}).Diagnostics {
			if d.Code == "TFCK_SPELLING" {
				got = append(got, d.Actual+": "+d.Suggestion)
			}
		}
		if strings.Join(got, "; ") != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Content that guards what it reads from an element cannot fail for its type.
func TestDynamicOfAnyType(t *testing.T) {
	for content, deferred := range map[string]bool{
		`a = part.value.name`:                                                true,
		`a = part.value["name"]`:                                             true,
		`a = part.value[part.key]`:                                           true,
		`a = lookup(part.value, "name")`:                                     true,
		`a = coalesce(try(part.value.name, null), part.value.b)`:             true,
		"dynamic \"inner\" {\n for_each = part.value.inner\n content {}\n }": true,
		`a = try(part.value.name, null)`:                                     false,
		`a = can(part.value.name) ? 1 : 2`:                                   false,
		`a = lookup(part.value, "name", null)`:                               false,
		`a = part.value`:                                                     false,
		`a = part.key`:                                                       false,
		`a = var.other.name`:                                                 false,
		"dynamic \"inner\" {\n for_each = try(part.value.inner, [])\n content { b = try(inner.value.b, null) }\n }": false,
	} {
		found := false
		for _, d := range check(t, Options{Root: t.TempDir(), Files: map[string][]byte{"main.tf": []byte("variable \"parts\" {\n type = any\n}\nvariable \"other\" {\n type = any\n}\nresource \"test_thing\" \"a\" {\n dynamic \"part\" {\n for_each = var.parts\n content {\n " + content + "\n }\n }\n}\n")}}).Diagnostics {
			found = found || d.Code == "TFCK_DYNAMIC" && d.Severity == "deferred"
		}
		if found != deferred {
			t.Errorf("%s: deferred %v, want %v", content, found, deferred)
		}
	}
}
