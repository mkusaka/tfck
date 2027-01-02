package analysis

import (
	"fmt"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

// A key or count is known during planning unless a computed attribute reaches
// the part of the expression that decides it. Unknown means tfck cannot say.
func TestExpansionDependsOnTheUsedPart(t *testing.T) {
	reg, err := provider.Load("../provider/testdata/aws-schema.json", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ meta, code string }{
		{`count = (local.len)`, ""},
		{`count = local.len + 1`, ""},
		{`count = local.len * 2`, ""},
		{`count = local.len - 1`, "TFCK_COUNT"},
		{`count = -local.len`, "TFCK_COUNT"},
		{`count = core::max(local.len, 2)`, ""},
		{`count = max(local.len, var.n)`, "TFCK_COUNT"},
		{`count = min(var.n, local.len)`, "TFCK_COUNT"},
		{`count = abs(var.n)`, "TFCK_COUNT"},
		{`count = var.create ? local.len : var.n`, "TFCK_COUNT"},
		{`count = var.create ? var.n : local.len`, "TFCK_COUNT"},
		{`count = false && local.derived == "" ? 1 : 0`, ""},
		{`count = true || local.derived == "" ? 1 : 0`, ""},
		{`count = local.use_computed && local.derived == "" ? 1 : 0`, ""},
		{`count = true && local.derived == "" ? 1 : 0`, "TFCK_APPLY_KEYS"},
		{`count = false || local.derived == "" ? 1 : 0`, "TFCK_APPLY_KEYS"},
		{`for_each = toset([[local.derived, var.name][1]])`, ""},
		{`for_each = toset([[var.name, local.derived][1]])`, "TFCK_APPLY_KEYS"},
		{`for_each = toset([{ a = var.name, b = local.derived }.a])`, ""},
		{`for_each = toset([{ a = var.name, b = local.derived }["b"]])`, "TFCK_APPLY_KEYS"},
		{`for_each = toset([for x in [var.name] : x])`, ""},
		{`for_each = toset([for x in [local.derived] : x])`, "TFCK_APPLY_KEYS"},
		{`for_each = toset([for x in [local.derived] : var.name])`, ""},
		{`for_each = { for i, x in [local.derived] : i => x }`, ""},
		{`for_each = toset([for x in [local.derived] : x if false])`, ""},
		{`for_each = toset([[for x in [local.derived] : var.name][0]])`, ""},
		{`for_each = toset([{ a = var.name, b = local.derived }][*].a)`, ""},
		{`for_each = toset([{ a = var.name, b = local.derived }][*].b)`, "TFCK_APPLY_KEYS"},
		{`for_each = toset([timestamp()])`, "TFCK_KEYS"},
		{`for_each = toset(keys({ a = local.derived }))`, ""},
		{`count = length({ a = local.derived })`, ""},
		{`for_each = toset(tolist([local.derived]))`, "TFCK_APPLY_KEYS"},
		{`for_each = toset(values({ a = var.name }))`, ""},
		{`for_each = toset(values({ a = local.derived }))`, "TFCK_APPLY_KEYS"},
		{`for_each = merge({ a = local.derived }, {})`, ""},
		{`for_each = toset(concat([var.name], [local.derived]))`, "TFCK_APPLY_KEYS"},
		{`for_each = toset([upper(var.name)])`, ""},
		// Checked with terraform plan: these calls are unknown as a whole.
		{`for_each = toset([upper(local.derived)])`, "TFCK_APPLY_KEYS"},
		{`for_each = toset(distinct(flatten([for n in [local.derived] : ["${n}-a"]])))`, "TFCK_APPLY_KEYS"},
		{`for_each = toset(split(",", join(",", [local.derived, "b"])))`, "TFCK_APPLY_KEYS"},
		{`for_each = toset(sort([local.derived, "b"]))`, "TFCK_APPLY_KEYS"},
		{`count = length(compact([local.derived]))`, "TFCK_APPLY_KEYS"},
		{`count = coalesce(local.derived, "a") == "a" ? 1 : 0`, "TFCK_APPLY_KEYS"},
		// The length of these is known.
		{`count = length(sort([local.derived, "b"]))`, ""},
		{`count = length(formatlist("%s-a", [local.derived]))`, ""},
		{`count = length(element([[local.derived]], 0))`, ""},
		{`for_each = toset([element(["a", local.derived], 0)])`, ""},
		{`for_each = toset([path.module])`, ""},
		{`for_each = toset([aws_sqs_queue.origin["a"].name])`, ""},
		{`for_each = toset([aws_sqs_queue.origin["a"].arn])`, "TFCK_APPLY_KEYS"},
		{`for_each = toset([aws_sqs_queue.singleton.arn])`, "TFCK_APPLY_KEYS"},
		{`count = length(keys(aws_sqs_queue.singleton))`, ""},
		{`count = length(aws_sqs_queue.app)`, ""},
		{`for_each = toset(["a-${local.derived}"])`, "TFCK_APPLY_KEYS"},
		{`for_each = toset(["a-${var.name}"])`, ""},
	} {
		t.Run(tc.meta, func(t *testing.T) {
			opt := snapshot(t, expansionFixture+fmt.Sprintf("\nresource \"aws_sqs_queue\" \"target\" {\n %s\n}\n", tc.meta))
			opt.Provider = reg
			assertExpansionDiagnostic(t, check(t, opt), "aws_sqs_queue.target", tc.code)
		})
	}
}
