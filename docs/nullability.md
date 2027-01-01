# Input contracts

Analyze both omission and explicit null. The caller's obligation and the value seen by a module are separate questions. A non-nullable input with a default still permits omission.

| Declaration | Omitted in concrete mode | Explicit null | Non-null value |
| --- | --- | --- | --- |
| nullable, no default | Required input error | null | Supplied value |
| nullable, non-null default | Default | null, overriding the default | Supplied value |
| nullable, null default | null | null | Supplied value |
| non-nullable, no default | Required input error | Null input error | Supplied value |
| non-nullable, non-null default | Default | Default | Supplied value |
| non-nullable, null default | Invalid declaration | Invalid declaration | Invalid declaration |

In symbolic mode, a missing root input remains unknown. A non-nullable type excludes null even though its value can be unknown. The same restriction does not apply recursively to every attribute or element. Module input conversion fills optional attributes. An optional field without a non-null default may still contain null. A default like an empty object can trigger nested defaults.

## Review rules

TFCK_DEFAULT_NON_NULL, TFCK_NULL_DEFAULT and TFCK_OVERRIDE_DEFAULT describe code that works as written. Only `--level info` shows them, and the strict profile makes them warnings.

| Code | Interpretation |
| --- | --- |
| TFCK_DEFAULT_NON_NULL | Both omission and explicit null select the declared default. Keep it when callers may omit the input. Remove it only if the API should require callers to supply a value. |
| TFCK_NULL | A non-nullable declaration has a null default or receives null without a usable default. |
| TFCK_NULLABLE | Invalid nullable flag. |
| TFCK_NULL_DEFAULT | An explicit null selects the default at this call site. |
| TFCK_OVERRIDE_DEFAULT | An explicit null overrides the non-null default. |
| TFCK_NULL_VALIDATION | A null check in validation repeats an existing non-null condition. |
| TFCK_NULL_CONFLICT | A validation requires null from a non-nullable variable. |
| TFCK_NULL_USE | Strict mode found a potentially unsafe use of a nullable input. Guard the operation or tighten the contract. |

An intentional combination can be reviewed and waived by diagnostic ID. A review warning alone does not fail CI. Debug output distinguishes null, non-null, maybe-null and redacted results. A trace never needs raw input values to explain this distinction.

## Reading the example

In [the example](../examples/nulls/main.tf), the parent object always exists. The delay has a non-null default. The owner key also exists after conversion, even if its value is null. Both try expressions have unreachable fallbacks. Reading a missing key from the labels map can fail and the fallback is useful.

Avoid rewriting every try to coalesce. The former handles dynamic evaluation errors. The latter evaluates its arguments and also skips empty strings. A conditional with an explicit null test preserves empty strings. Use a guard when accessing an attribute of a potentially null object.

The compatibility job runs `python3 scripts/nullability.py` against Terraform 1.15.0 console and validate. See the [variable reference](https://developer.hashicorp.com/terraform/language/block/variable), [optional attributes](https://developer.hashicorp.com/terraform/language/expressions/type-constraints) and [try semantics](https://developer.hashicorp.com/terraform/language/functions/try).

## Additional edge cases

- A strict symbolic check of a direct nullable input to count or for_each can emit TFCK_NULL_META. An invalid concrete value is an error at evaluation time.
- A strict literal check of null supplied to a non-null optional attribute default emits TFCK_OPTIONAL_DEFAULT. An omitted optional field alone is expected.
- Direct input validation of the form `var.name != null && var.name != ""` can refine subsequent coalesce and null checks. An OR cannot establish both facts. The validation is checked before its own postconditions are available.
- When a null guard selects a branch, the fallback checker uses the guard only in that branch. It does not reuse those facts in siblings, other module instances or later revisions.
- try and can do not hide references to undeclared variables, locals or modules. A failed lookup of a dynamic map key is a different case.
- An input flag must be constant and convertible to bool using Terraform conversion rules. A numeric zero and the string "0" have different behavior.
- A known value from one concrete run is insufficient evidence to remove a guard from the interface. TFCK_NULL_USE is limited to direct symbolic variable traversals in strict mode. Nested expressions and unsupported control flow may remain unclassified.

For a resolved single module instance, try and can checks follow a declared output even when the output value is null. They avoid assuming that a conditional or dynamically indexed module instance exists. Direct nested input assignments retain source locations across local module calls. A transformed expression with no proven input correspondence falls back to its assignment location.
