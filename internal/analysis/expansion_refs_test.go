package analysis

import (
	"fmt"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

const expansionFixture = `
variable "create" { type = bool }
variable "n" { type = number }
variable "name" { type = string }
variable "items" { type = map(string) }
variable "names" { type = list(string) }
variable "uncertain" { type = any }
locals {
  names = [var.name]
  len = length(var.items)
  proven = (max(local.len, 2) + min(local.len, 1)) * 2
  derived = aws_sqs_queue.app[0].arn
  projected = toset([for k, v in aws_sqs_queue.origin : k])
  use_computed = false
}
resource "aws_sqs_queue" "app" {
  count = var.create ? 1 : 0
  name = var.name
}
resource "aws_sqs_queue" "singleton" {}
resource "aws_sqs_queue" "origin" {
  for_each = { for k, v in var.items : k => v }
  name = each.value
}
data "sample" "remote" { depends_on = [aws_sqs_queue.singleton] }
data "sample" "planned" {
  name = var.name
  filter { values = local.names }
}
data "sample" "managed" { name = aws_sqs_queue.app[0].name }
data "sample" "indirect" { name = data.sample.managed.name }
check "input" {
  assert {
    condition = var.create
    error_message = "Set the flag"
  }
}
`

func TestExpansionChecks(t *testing.T) {
	reg, err := provider.Load("../provider/testdata/aws-schema.json", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, meta, code string }{
		{"conditional count", "count = var.create ? 1 : 0", ""},
		{"count arithmetic and local aliases", "count = local.proven", ""},
		{"unproven input count", "count = var.n", "TFCK_COUNT"},
		{"unconstrained number in count arm", "count = var.create ? var.n : 0", "TFCK_COUNT"},
		{"fractional arm", "count = var.create ? 1 : 0.5", "TFCK_COUNT"},
		{"negative arm", "count = var.create ? 1 : -1", "TFCK_COUNT"},
		{"apply-dependent count guard", `count = local.derived == "" ? 1 : 0`, "TFCK_APPLY_KEYS"},
		{"apply-dependent unproven count", `count = local.derived == "" ? var.n : 0`, "TFCK_APPLY_KEYS TFCK_COUNT"},
		{"ambiguous and apply-dependent count", `count = local.derived == data.sample.remote.name ? 1 : 0`, "TFCK_COUNT"},
		{"data-dependent count guard", `count = data.sample.remote.name == "" ? 1 : 0`, "TFCK_COUNT"},
		{"fixed slice may fail on data source", "count = length(slice(data.sample.remote.items, 0, 3))", "TFCK_COUNT"},
		{"configured count guard", `count = aws_sqs_queue.app[0].name == "" ? 1 : 0`, ""},
		{"count ignores splat values", "count = length(aws_sqs_queue.app[*].arn)", ""},
		{"input map", "for_each = var.items", ""},
		{"input set", "for_each = toset(var.names)", ""},
		{"unknown type", "for_each = var.uncertain", "TFCK_KEYS"},
		{"object from an unknown type", "for_each = { for k, v in var.uncertain : k => v if v != null }", ""},
		{"computed key from an unknown type", "for_each = { for v in var.uncertain : v.name => v }", "TFCK_KEYS"},
		{"fixed or unknown keys", `for_each = var.names == null ? { a = 1 } : merge(var.uncertain)`, ""},
		{"computed or unknown keys", `for_each = var.names == null ? { (var.names[0]) = 1 } : merge(var.uncertain)`, "TFCK_KEYS"},
		{"merged unknown types", "for_each = merge(var.uncertain, {})", ""},
		{"one arm of an unknown type", `for_each = var.names == null ? {} : var.uncertain`, "TFCK_KEYS"},
		{"list from an unknown type", "for_each = [for v in var.uncertain : v]", "TFCK_KEYS"},
		{"last of equal keys is computed", `for_each = { a = { a = "x", a = local.derived }.a }`, ""},
		{"resource splat", "for_each = toset(aws_sqs_queue.app[*].arn)", "TFCK_APPLY_KEYS"},
		{"singleton splat", "for_each = toset(aws_sqs_queue.singleton[*].arn)", "TFCK_APPLY_KEYS"},
		{"resource alias", "for_each = toset([local.derived])", "TFCK_APPLY_KEYS"},
		{"apply-dependent unproven keys", `for_each = local.derived == "" ? var.uncertain : var.items`, "TFCK_APPLY_KEYS TFCK_KEYS"},
		{"ambiguous and apply-dependent keys", "for_each = toset([local.derived, data.sample.remote.name])", "TFCK_KEYS"},
		{"computed map key", `for_each = { (local.derived) = "value" }`, "TFCK_APPLY_KEYS TFCK_KEYS"},
		{"value only", "for_each = { app = local.derived }", ""},
		{"chaining", "for_each = aws_sqs_queue.origin", ""},
		{"projecting keys", "for_each = toset([for k, v in aws_sqs_queue.origin : k])", ""},
		{"aliased key projection", "for_each = local.projected", ""},
		{"unreachable computed attribute", "for_each = local.use_computed ? toset([local.derived]) : toset(var.names)", ""},
		{"filtering by resource value", `for_each = { for k, v in aws_sqs_queue.origin : k => v if v.arn != "" }`, "TFCK_APPLY_KEYS"},
		{"configured splat", "for_each = toset(aws_sqs_queue.app[*].name)", ""},
		{"configured by iteration", "for_each = toset([for v in aws_sqs_queue.origin : v.name])", ""},
		{"omitted optional is not computed", "for_each = toset(aws_sqs_queue.app[*].name_prefix)", "TFCK_KEYS"},
		{"data source", "for_each = tomap(data.sample.remote.items)", "TFCK_KEYS"},
		{"data source read during planning", `count = data.sample.planned.name == "" ? 1 : 0`, ""},
		{"list from a data source read during planning", "count = length(slice(data.sample.planned.items, 0, 3))", ""},
		{"data source refers to a managed resource", `count = data.sample.managed.name == "" ? 1 : 0`, "TFCK_COUNT"},
		{"data source refers to a managed resource indirectly", `count = data.sample.indirect.name == "" ? 1 : 0`, "TFCK_COUNT"},
		{"ambiguous fallback", `for_each = toset([try(var.names[0], local.derived)])`, "TFCK_KEYS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt := snapshot(t, expansionFixture+fmt.Sprintf("\nresource \"aws_sqs_queue\" \"target\" {\n %s\n}\n", tc.meta))
			opt.Provider = reg
			r := check(t, opt)
			assertExpansionDiagnostic(t, r, "aws_sqs_queue.target", tc.code)
			assertExpansionDiagnostic(t, r, "", "TFCK_CONDITION")
		})
	}
}

func TestForwardedCountProof(t *testing.T) {
	for _, tc := range []struct{ name, rows, limit, want string }{
		{"lengths through aliases", "var.names", "local.limit", ""},
		{"runtime source", "data.fixture.remote.names", "local.limit", "TFCK_COUNT"},
		{"unconstrained limit", "var.names", "var.limit", "TFCK_COUNT"},
		{"fractional limit", "var.names", "var.enabled ? 1.5 : 0", "TFCK_COUNT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt := snapshot(t, fmt.Sprintf(`variable "names" { type = list(string) }
variable "enabled" { type = bool }
variable "limit" { type = number }
data "fixture" "remote" {
  depends_on = [terraform_data.first]
}
resource "terraform_data" "first" {}
locals {
  rows = slice(%s, 0, 3)
  subnets = [for i, row in local.rows : tostring(i)]
  limit = max(length(local.subnets), length(local.rows))
}
module "child" {
  source = "./child"
  names = local.rows
  subnets = local.subnets
  enabled = var.enabled
  limit = %s
}`, tc.rows, tc.limit))
			opt.Files["child/main.tf"] = []byte(`variable "names" { type = list(string) }
variable "subnets" { type = list(string) }
variable "enabled" { type = bool }
variable "limit" { type = number }
locals { limit = max(length(var.subnets), var.limit) }
resource "terraform_data" "sample" {
  count = var.enabled && local.limit >= length(var.names) ? local.limit : 0
  input = count.index
}`)
			assertExpansionDiagnostic(t, check(t, opt), "module.child.terraform_data.sample", tc.want)
		})
	}
}

func TestExpansionWithoutSchema(t *testing.T) {
	opt := snapshot(t, expansionFixture+`
resource "aws_sqs_queue" "keys" { for_each = local.projected }
resource "aws_sqs_queue" "unverified" { for_each = toset([local.derived]) }
`)
	r := check(t, opt)
	assertExpansionDiagnostic(t, r, "aws_sqs_queue.keys", "TFCK_SCHEMA")
	var deferred bool
	for _, d := range r.Diagnostics {
		if d.Address == "aws_sqs_queue.unverified" {
			if d.Code == "TFCK_APPLY_KEYS" {
				t.Fatal(d)
			}
			deferred = deferred || d.Code == "TFCK_KEYS" && d.Severity == "deferred"
		}
	}
	if !deferred {
		t.Fatal(r.Diagnostics)
	}
}

func TestExpansionRepresentativeError(t *testing.T) {
	opt := snapshot(t, `
variable "items" { type = map(object({ name = string })) }
resource "sample" "target" {
  for_each = var.items
  name = each.value.missing
}
`)
	r := check(t, opt)
	for _, d := range r.Diagnostics {
		if d.Code == "TFCK_KEYS" {
			t.Fatal(d)
		}
	}
	for _, d := range r.Diagnostics {
		if d.Code == "TFCK_EXPRESSION" && d.Severity == "error" && d.Certainty == "possible" {
			return
		}
	}
	t.Fatal(r.Diagnostics)
}

func TestExpansionChecksAcrossModule(t *testing.T) {
	for _, tc := range []struct{ name, source, code string }{
		{"input list", "var.names", ""},
		{"computed list", "aws_sqs_queue.app[*].arn", "TFCK_APPLY_KEYS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt := childSnapshot(t, expansionFixture+fmt.Sprintf(`
module "forward" {
  source = "./child"
  names = %s
}
resource "aws_sqs_queue" "target" {
  for_each = module.forward.names
}
`, tc.source))
			opt.Strict = false
			opt.Files["child/main.tf"] = []byte(`
variable "names" { type = list(string) }
resource "aws_sqs_queue" "target" { for_each = toset(var.names) }
output "names" { value = toset(var.names) }
`)
			var err error
			opt.Provider, err = provider.Load("../provider/testdata/aws-schema.json", "")
			if err != nil {
				t.Fatal(err)
			}
			r := check(t, opt)
			assertExpansionDiagnostic(t, r, "aws_sqs_queue.target", tc.code)
			assertExpansionDiagnostic(t, r, "module.forward.aws_sqs_queue.target", tc.code)
		})
	}
}

func assertExpansionDiagnostic(t *testing.T, r Report, address, code string) {
	t.Helper()
	if r.Errors != 0 {
		t.Fatalf("unexpected errors: %+v", r.Diagnostics)
	}
	want := map[string]bool{}
	for code := range strings.FieldsSeq(code) {
		want[code] = true
	}
	for _, d := range r.Diagnostics {
		if d.Address != address {
			continue
		}
		severity, certainty := "deferred", "unknown"
		if d.Code == "TFCK_APPLY_KEYS" || d.Code == "TFCK_NULL_META" {
			severity, certainty = "warning", "possible"
		}
		if !want[d.Code] || d.Severity != severity || d.Certainty != certainty {
			t.Errorf("%s: unexpected diagnostic %+v (want %q)", address, d, code)
		} else {
			delete(want, d.Code)
		}
	}
	for code := range want {
		t.Errorf("%s: missing %s; got %+v", address, code, r.Diagnostics)
	}
}
