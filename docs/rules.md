# Validation and fallback diagnostics

Rules apply to both the compatible and strict profiles. A warning does not increment the error count. A possible warning describes a reachable problem under some inputs. A deferred diagnostic identifies a check that needs additional information.

## Comparing input validation with provider constraints

A catalog can declare an inclusive integer range or allowed string values for a resource argument. tfck follows direct variable assignments and supported projections of `each.value` from a map of objects. For the latter, it recognizes an unfiltered `alltrue([for item in values(var.items) : ...])` validation or a comprehension over the map itself.

- **TFCK_RANGE** reports an explicit integer endpoint beyond the provider's range. For example, `var.delay >= 0 && var.delay <= 1200` allows values above a provider maximum of 900. Adding another validation with `var.delay < 901` closes this gap. Integer guards such as `floor(var.delay) == var.delay` are supported.
- **TFCK_ENUM** reports a string explicitly allowed by a validation and excluded by the provider enumeration. Supported forms include `contains(["small","large"],var.size)` and equality alternatives joined with `||`.

These checks intersect supported validations for the same input. They skip impossible intersections, missing endpoints, unsupported conditions, explicit inputs, child modules and concrete mode. They compare integer witnesses only. Fractional values and general logical implications are outside their scope. The warning points to the validation and links the provider assignment as related evidence.

## Redundant fallbacks

The expression walker uses facts about runtime errors, type and nullability. It does not invoke functions to test whether a fallback is selected. It skips scoped comprehension bodies when the binding could shadow a name.

| Diagnostic | Condition | Example |
| --- | --- | --- |
| TFCK_TRY | An argument is safe, so subsequent arguments cannot be selected | `try(null, "default")` returns null |
| TFCK_CAN | The argument resolves without a dynamic error, including when null | `can(var.optional)` |
| TFCK_COALESCE | A non-null, nonempty first value wins and later arguments are safe and have the same primitive type | `coalesce("fixed", "fallback")` |
| TFCK_COALESCELIST | A tuple has a known length, proving that an empty argument is skipped or a nonempty argument wins | `coalescelist([], ["fixed"])` |
| TFCK_LOOKUP | A non-null object already declares the requested key | `lookup({a=1}, "a", 0)` |
| TFCK_NULL_BRANCH | A null comparison cannot select one branch | `var.n == null ? 0 : var.n` when `nullable = false` |
| TFCK_CONVERSION | The input already has the requested primitive or collection type | `tolist(var.items)` for `list(string)` |

A nullable value can be evaluated safely. Dereferencing it may still fail. Use an explicit null comparison if null should select the default. String `coalesce` also skips empty strings. An unknown map key, an optional attribute, or a conversion that changes element types needs separate reasoning. Treat these warnings as review prompts because transformations can change evaluation order, sensitivity propagation, or the result type.

A condition such as `var.config != null ? try(var.config.name, "default") : "off"` establishes that `var.config` is non-null only in the first branch. If its declared object type contains `name`, the attribute access succeeds even when the attribute itself is null. The reverse comparison establishes the same fact in the second branch. Branch facts are discarded before visiting sibling expressions. The analyzer avoids reporting an unreachable null branch solely because concrete mode selected an overridable default.

For a declared optional object key, input conversion supplies either the configured value, a default, or null. In each case a subsequent `lookup` on that key returns the supplied value. tfck requires a proven non-null object and a literal key before warning.

Strict mode additionally reports **TFCK_NULL_USE** when an operation may consume a nullable variable where a non-null value is expected. Treat this as a contract review. Nullability alone does not establish that the problematic path executes.
