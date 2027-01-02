# Validation and fallback diagnostics

The validation and fallback rules apply to both profiles. Warnings about nulls that only an unseen caller could pass require strict symbolic mode. A warning does not increment the error count. A finding with possible certainty describes a reachable problem under some inputs. An error inside an instance or comprehension of unknown size is still an error with possible certainty, because every instance or element would fail. A deferred diagnostic means a check could not be performed with the available information. An unknown value alone does not cause deferral if the check was performed on a representative instance.

## Instance expansion

- **TFCK_COUNT** is deferred if tfck cannot prove a count is plan-known and a non-negative integer. The integer proof handles literals, conditionals, `length`, `min` and `max`, local aliases, addition and multiplication, and numeric arguments forwarded through local modules. Proving the integer contract does not prove a data-source-dependent count is plan-known.
- **TFCK_KEYS** is deferred if tfck cannot establish a valid collection type and plan-known keys. Unknown input maps or sets of strings and key-preserving projections need no deferral. Unknown map values do not determine instance keys. `merge`, `tomap` and a `for` expression that keeps the keys always give a map or an object, so their input can have the type `any`.
- **TFCK_APPLY_KEYS** is a warning with possible certainty. It identifies a count or instance key that may depend on an omitted managed resource attribute marked computed in the provider schema, such as a set made from resource IDs. A configured attribute derived from inputs does not trigger it. tfck follows locals, modules, comprehensions and functions: `distinct`, `join` or `try`, for example, are unknown as a whole if any part of an argument is, while the length of `sort(list)` stays known. For partially evaluated expansions, ambiguity takes precedence over an apply dependency, so missing schema information and ambiguous paths stay deferred. A data source counts as known during planning, unless its arguments refer to a managed resource or `depends_on` applies to it or to a module call around it; Terraform then reads it during apply, and the check stays deferred. Some results are computed but known in the plan, such as `aws_acm_certificate.domain_validation_options`. The provider source tells which, if `tfck init --provider-source` has read it. Without it, tfck assumes this of collections of objects. An unambiguous apply dependency warns. If validity is also unproven, tfck emits both the warning and the deferred check. Only a plan-known dependency with proven validity is silent for these expansion checks.
- **TFCK_NULL_META** warns in strict symbolic mode about nullable inputs used directly for expansion or potentially null elements in a plan-known string set. A possibly null set element does not defer the key check. Concrete null keys still fail in both profiles.
- **TFCK_CONDITION** stays deferred when a condition cannot be decided. A false one is an error, or a warning in a `check`. One that is null or cannot become a boolean is an error everywhere. For a validation using only boolean operators, literals and its own symbolic boolean input, tfck checks both booleans (and null if allowed). It decides the validation only if every case evaluates to the same boolean. A comprehension filter proven false for every element yields an empty result without evaluating representative keys or values.
- A representative instance supplies types for checks inside the instance. Its type does not by itself prove a conditional result mismatch when an arm reads an instance that might not exist. tfck keeps mismatches that do not depend on that assumption, including ordinary incompatible arms and an index guaranteed by a count lower bound. Marks on representative values do not mark the collection's keys. For example, a module may export a sensitive password alongside a public ID: projecting the IDs or using the module map as `for_each` does not itself produce a mark error. If a transformation loses a mark's location, tfck keeps the value redacted and defers the check rather than reporting an error based on that mark.

## Terraform language checks

- **TFCK_ARGUMENT**, **TFCK_BLOCK** and **TFCK_REQUIRED** check names and required items in language blocks, including conditions and provider requirements. Module inputs are checked against a loaded child; backend, cloud and provider-specific bodies are not treated as fixed argument lists. Reserved meta-arguments and block names are errors. The `_` escape block passes its contents through as configuration instead of interpreting them as metadata. **TFCK_META** covers invalid forms such as nonconstant lifecycle flags, nonstatic dependency lists, and references in `provider_meta`. **TFCK_NAME** checks the provider name implied by a resource type when no `provider` argument is present. tfck does not enforce `required_version`, validate `state_store` configuration, or evaluate init-time provider requirements that use const inputs or functions.
- **TFCK_SENSITIVE** reports a root output that returns a sensitive value, including a marked member of a collection, without `sensitive = true`. Child outputs pass sensitivity to their callers. `nonsensitive()` clears sensitivity on its argument, not on separately marked members.
- **TFCK_EPHEMERAL** reports ephemeral root outputs, child outputs and inputs missing `ephemeral = true`, and ephemeral `count` values or `for_each` keys. An ephemeral map value need not affect the keys. Managed and data arguments can receive ephemeral values only at schema-declared write-only attributes; without a schema this check is skipped. `terraform_data` uses its built-in schema. Provider, provisioner, connection and ephemeral resource arguments, locals and lifecycle conditions can accept ephemeral values. For a known-empty expansion tfck follows ephemeral inputs only into top-level arguments.
- **TFCK_LIFECYCLE_PATH** checks `ignore_changes` traversal syntax and paths against a known schema. `all`, constant indices and map keys are supported. For `replace_triggered_by`, tfck also checks attribute paths on referenced resources when their schemas are known. Terraform can leave those paths unchecked until plan.

### Override files

`override.tf`, `override.tf.json`, `*_override.tf`, and `*_override.tf.json` are applied after base files, in filename order. Overrides replace attributes and whole groups of nested blocks of the same type, including dynamic blocks. Resource lifecycle settings merge by argument, locals by name, and `required_providers` by provider name. A backend or cloud override replaces the previous backend configuration. An override that requires a base declaration reports **TFCK_REQUIRED** if none matches. Findings use the source range of the argument that survives the merge, so editor diagnostics and `tfck --fix` can target the file that supplied it. Ambiguous JSON merges and unsupported override semantics produce **TFCK_SCOPE** instead of guessing at the resulting declaration.

## Comparisons and permitted values

- **TFCK_COMPARE** warns about an equality test whose result never changes. Terraform does not convert the operands of `==` and `!=`: `var.names == []` is always false for a `list(string)`, even when the list is empty, and `var.port == "80"` is always false for a number. Use `length(var.names) == 0` instead. The rule needs a declared type on one side, followed through attributes, local aliases, `each.value` and `for` variables, and a constant on the other. It also warns when a string constant is outside the values that the validation of the input permits.
- **TFCK_KEY_COVERAGE** warns when a validation permits a value that has no entry in a constant map, as with `local.size[var.env]` where `size` lacks `stg`. An index inside `try`, `can`, a conditional or a short-circuit operator is not reported. It also warns when only some entries have the attribute that is read, as in `local.env[var.env].size` where `prod` has no `size`, and when the default in `lookup(local.env, var.env, {}).size` lacks it.
- **TFCK_OPTIONAL_USE** warns when an optional attribute without a default is used where null fails: as an operand or in a string, as in `var.app.port + 1`, in a `for` expression or function that needs a value, or by reading an attribute of it, as in `var.app.network.id`. Callers that omit it then fail. Elements of a collection are followed through `for` expressions without a filter and through `each.value`. It is not reported behind a condition, `try` or `can`, in a block with `count`, in dynamic content, or if a validation mentions the attribute.
- **TFCK_DEFAULT_INVALID** warns when a default does not satisfy the validation of its own input, so that every plan that omits the input fails. This includes a validation that fails with an error, such as `length(var.name)` for a null default, and one whose result is null.

## Cases

Symbolic analysis keeps inputs unknown, so it misses errors that need one particular value. tfck therefore repeats the analysis with some root inputs fixed and the others still unknown:

- each boolean input set to true and to false,
- each string that the validation of an input permits,
- two such inputs together if one condition depends on both, as in `var.a && var.b`, for up to 32 combinations,
- each `*.tfvars` and `*.tfvars.json` file in the root, or up to two directories below it if they hold no configuration (such as `envs/prod.tfvars`), combined with the defaults and the files that Terraform loads by itself. One run then covers every environment that has a file,
- without such files, every input with a default omitted at once. A failure means that a caller has to set an input that looks optional; remove its default to say so.

A new error becomes a warning with its usual code and the case at the end of the message, for example `Invalid index, when var.create is false` for `aws_x.this[0]` where `count` depends on `create`, or `Failed validation, when using prod.tfvars`. Values pass through locals, module arguments and provider checks like any other input. Only expressions that Terraform always evaluates are reported, since an instance that might not exist can depend on the same input. A boolean or string that the input's own validation rejects is skipped, and so are failed preconditions, except with variable files. The editor adds the findings of cases in the background, after the general ones. `--fix` chooses its repairs without cases and shows what they find afterwards, and concrete mode has only one. At most 512 values, 512 files and 512 test runs are tried, and **TFCK_LIMIT** tells if there are more.

JSON diagnostics list the cases named in the message, in the same order, under `cases`: each entry gives `inputs`, `files`, or `defaults_omitted: true` with the input names in `omitted`. `more_cases` counts cases not named in the message, and sensitive or ephemeral input values are never included.

## Test files

Symbolic mode also reads `*.tftest.hcl` and `*.tftest.json` files, in the root, in `tests` and in directories up to two levels below the root that have no configuration of their own. Nothing is executed. Each `run` is a [case](#cases): the module that it selects is analyzed with the variables of the file and the run, and its assertions are evaluated in that module.

- References to undeclared variables, resources, outputs and runs, a value of the wrong type, invalid arguments and an `expect_failures` entry without custom conditions are errors, as in `terraform test`. A run waits for the ones above it, unless both are parallel and have states of their own, and for those that it reads. A reference to a run that waits for this one is an error.
- **TFCK_TEST** reports an assertion that fails with the values in the file. Only a condition, or a part of one joined with `&&`, whose references are all known is decided. Assertions are not decided when the run overrides a module, limits the plan with `target` or expects failures.
- TFCK_TEST warns about a required variable that the file does not supply, since `terraform test -var` or the environment can, about a variable that the module does not declare, and about an override of a resource that does not exist.
- An error in the module that needs the inputs of a run is a warning that names the run.

A run of an installed module is not evaluated.

## Dynamic blocks

When a dynamic block's collection is unknown, tfck evaluates one representative using the iterator's key and element types. It preserves element types through supported comprehensions, conditionals and collection functions. Expression and schema errors inside the representative have possible certainty. If no single element type is known, as with `type = any`, the content is still checked for its names, required arguments and constants. `TFCK_DYNAMIC` is deferred only if the content uses an attribute of the element outside of `try`, `can` or a `lookup` with a default, because tfck cannot tell whether each element has it.

**TFCK_SPELLING** warns about a probably misspelled attribute of a value with the type `any`, as in `projection_type = index.value.projectino_type`. Terraform notices it only if a caller passes such a value, and behind `try` never: the setting of the caller is silently ignored. The name must occur nowhere else in the configuration, and differ by one letter from the argument that receives it or from another attribute that is read from the same value. Plurals, numbers and underscores are differences on purpose.

Terraform does not look at the content of a dynamic block whose collection is empty. tfck warns about an argument name, a constant or a missing argument there that fails as soon as the collection has an entry. It does not judge values that depend on other parts of the configuration, since those often rely on the entry as well.

Provider cardinality checks combine static blocks with conservative collection bounds from types, cty refinements and expressions. For example, `enabled ? [rule] : []` contributes zero or one block. A comprehension filter can lower the minimum, and converting to a set or normalizing set-backed blocks can collapse duplicates. If no count in the interval satisfies the provider's limits, tfck reports an error. It defers when only some counts satisfy them and stays silent when all do. Bounded counts do not replace representative validation of block contents.

Attribute repairs and `TFCK_HIDDEN_ATTRIBUTE` use the collection's exact element shape when it is known, including with custom iterators and nested dynamic blocks. They do not infer a shape from one element of a heterogeneous collection.

## Facts from the provider schema

These checks need a schema, but no catalog and no list maintained in tfck.

- **TFCK-V013** reports a resource, data source, ephemeral resource or action type that the selected provider does not have. It needs the provider's complete schema; a snapshot trimmed by hand gives false reports.
- **TFCK-V012** warns about a value outside the range or list in the argument's own description, such as `Possible values: ["A", "B"]` or `must be between 1 and 65535`. Some providers state such limits without validating them. Only complete statements are read; a range with a unit, an exception or a fraction is ignored. Case is ignored as well. If the live provider rejects the value, its own message is shown instead. The same limits are compared with variable validations below.
- **TFCK-V004** also covers deprecated resource types and nested blocks.

## Repair details

Provider diagnostics name identifier-only paths such as `ingress.from_portt`, without indices, labels or values. Native HCL uses the argument name for unsupported or computed arguments, the expression (or its traceable input) for a rejected value, and a block header for missing arguments or block counts. If an RPC path cannot identify a single block, tfck uses the closest unambiguous header. JSON retains expression-level ranges for nested values.

A computed-only argument of a resource (`TFCK-V003`) is an error for every value but a literal null: Terraform rejects `arn = var.name` even if the variable is null, because it checks the configuration before it knows. Inside a block, a possibly null value is not reported, as Terraform looks into dynamic blocks later. Neither is one of a deprecated argument (`TFCK-V004`). A conversion (`TFCK-V006`) is different: a list never becomes a number, not even if it is null, so Terraform rejects `delay_seconds = var.names` whatever the value is. tfck reports that for unknown values as well, and as a warning if only the entries of an unknown collection have the wrong type. The live provider can still reject other configurations. An unsupported argument name (`TFCK-V001`) is an error even when its value is null.

Unsupported object attributes name the requested attribute and list up to eight valid attribute identifiers on an unmarked object. A nearby spelling is suggested when available. Undeclared references name the missing declaration. A suggestion replaces just the last label if that is the only difference, or shows the full address otherwise. Type errors show the expected and actual types when available. For example, `object({name=string, port=number})` describes an object with two fields. Diagnostics do not copy raw HCL error text or include input values in their IDs.

## References and calls

These checks need no values, so they also cover branches that are not taken, loops over nothing, and `try` and `can`.

- A reference to a resource or data source with `count` or `for_each` needs an instance key, and one without them has none. Both are **TFCK_REFERENCE** errors, as is a bare word such as `tcp` where a string was meant.
- An attribute that the schema of a resource lacks is a **TFCK_EXPRESSION** error. Terraform rejects it even inside `try`.
- A function that does not exist, or with the wrong number of arguments, is a **TFCK_EXPRESSION** warning where Terraform would not evaluate it: `try(uper(var.name), "")` always returns the fallback.
- A destroy-time provisioner can only refer to `self`, `count.index` and `each.key` (**TFCK_PROVISIONER**).
- `self` in postconditions and provisioners has the attributes of the resource, and the values of its arguments.
- A local module whose directory does not exist is a **TFCK_MODULE** error.
- Every variable file in the root is parsed. A name that is not declared, but resembles a variable that the file does not set, is a **TFCK_REFERENCE** warning, since Terraform ignores it.
- A type such as `aaws_instance`, whose prefix is one letter away from a provider with that type, is a **TFCK-V013** error.

## Unused code

**TFCK_UNUSED** has the level `info`, so `tfck --level info` shows it. It looks at every module and caller in the repository:

- variables, locals and data sources that nothing refers to. A variable's own validation does not count;
- the same for values that only go to another unused local, or to an input of a local module that does not use it, over any number of modules: `var.deep is never used: it only goes to module.b.deep, which is not used either`;
- inputs that no caller sets, which therefore always have their default;
- outputs that no caller reads;
- modules that nothing calls, if a module next to them is called and they have no backend, provider configuration, lockfile or variable files of their own.

Callers outside of the repository are not known, so for a published module this is information, not a problem. A module object that is passed on as a whole counts as a use of all outputs. A module is skipped if a JSON file spells a name that it refers to with escapes. `tfck -k 'variable:unused, local:unused' --delete` removes such declarations with the arguments that callers pass for them.

## Rule levels

Put a `.tfck.hcl` in the root module or any parent directory to change the level of a rule:

```hcl
rules {
  TFCK_DEFAULT_NON_NULL = "off"
  TFCK_TRY              = "error"
  TFCK-V004             = "warn"
}
```

The nearest file applies as a whole; files are not merged. The search ends at the directory that contains `.git`. Rules that are not listed keep their default level, and the file takes precedence over `--profile`, which still decides which checks run.

`off` hides every finding of that rule, including checks that were not performed, and `tfck --fix` does not repair it. Text output counts hidden findings and JSON lists their IDs under `suppressed`. `warn` and `error` change findings and the exit status but not deferred checks, which would otherwise look like results. Diagnostic IDs do not change. Syntax errors always stay errors, and `TFCK_EVAL` cannot be configured.

`TFCK_UNTYPED` lists root variables without a type. Without one, a wrong value is found only where it is used, if at all. Write `type = any` if that is intended.

Two rules run only when this file sets them to `warn` or `error`. They look at the root module and report valid configuration:

- `TFCK_UNPINNED` lists registry modules without a version, Git sources without a `ref` and providers without a version constraint.
- `TFCK_LEGACY` lists `list.0` indexes, templates such as `"${var.a}"` that contain only an expression, and `lookup` without a default.

An unknown rule, level or block is an error with exit status 2. The editor shows it as `TFCK_CONFIG`, uses the default levels, and reanalyzes when the file changes on disk.

To hide a single finding, use an inline suppression instead.

## Inline suppressions

Use `# tfck:ignore CODE[,CODE...] reason` in a native `.tf` or `.tfvars` file. `//` and single-line `/* ... */` comments also work. List at least one public `TFCK_*` or `TFCK-V*` code; wildcards are not supported and the reason is optional. A trailing comment matches findings that start on its line. A comment on its own line matches the next line that is not blank or a comment. Before a block, it covers only findings anchored at the header. Text inside strings, heredocs or JSON is not a comment.

Suppressed findings do not affect the exit status, appear in editor diagnostics or get repaired by `--fix`. The editor can add an ignore for a warning as a quick fix. Text counts suppressions, JSON lists their diagnostic IDs under `suppressed`, and SARIF retains inline-suppressed results with `suppressions[].kind` set to `inSource`. Reasons are not copied into diagnostic reports. Syntax errors, `TFCK_EVAL` and other deferred findings remain visible.

`TFCK_IGNORE` warns when a comment is malformed, names an unknown code or suppresses nothing. An otherwise valid comment does not warn when tfck cannot tell whether it is stale, for example when an input is unknown, an instance was skipped, a provider check did not run, or the current mode or profile disables that check.

## Automatic fixes

`tfck --fix` applies verified edits in native `.tf` files of the selected places. It skips installed modules, symlinks, `.terraform`, JSON, variable input files, and the lockfile. It also skips edits to local modules outside of these places, names the directory to add, and never writes those edits even with `--unsafe`. Safe fixes require a unique nearest spelling and a source position that identifies the token. In particular, a shape observed only in one instance or loop element is not enough to repair an attribute. Object key replacements are skipped if the proposed key could overwrite an existing entry. If no lockfile selects the version of the provider, the repair of a misspelled argument counts as unsafe.

| Diagnostic | Safety | When an edit is available |
| --- | --- | --- |
| `TFCK_EXPRESSION`, `TFCK_REFERENCE` | Safe | Misspelled object attribute or declaration reference; only one identifier is replaced |
| `TFCK-V001` | Safe | Unsupported provider argument at its name in native HCL, including in static or dynamic nested blocks, not a block type |
| `TFCK_ARGUMENT`, `TFCK_BLOCK` | Safe | Close language argument or block name when the range identifies that name in native HCL |
| `TFCK_EXTRA` | Safe | Discarded literal object key with a unique replacement that does not collide |
| `TFCK_HIDDEN_ATTRIBUTE` | Safe | Exact object shape under `try`, `can` or `lookup`; quoted keys must match their raw source spelling |
| `TFCK_COMPARE` | Unsafe | `x == []` or `x != {}` becomes a test of `length(x)`. This changes the result, which was constant, and fails if `x` can be null |
| `TFCK_TRY` | Unsafe | A successful literal makes later literal expressions unreachable; preceding attempts are kept |
| `TFCK_LOOKUP` | Unsafe | Literal object and key with an existing entry, and an unmarked constant fallback; uses indexing to return the entry |
| `TFCK_NULL_BRANCH` | Unsafe | Constant null test and constant result arms of the same type |
| `TFCK_CONVERSION` | Unsafe | Identity conversion of a primitive literal or of a local initialized by a conversion of a literal collection |
| `TFCK_DUPLICATE_KEY` | Unsafe | Removes earlier copies of a literal key only when their discarded values are constant and all keys are static |
| `TFCK_COERCE` | Unsafe | Makes a primitive conversion explicit on a constant expression; conditional arms must be non-null constants whose types unify to string |

`--unsafe` is required for these rewrites. The constant checks exclude references and function calls and require a known, unmarked result without errors. Thus a literal winner in `try` is independent of inputs and any earlier attempts are unchanged. Replacing `lookup` keeps the same object entry, including a typed null, without dropping any marks or errors from the eager arguments. For a null branch, the condition is constant and equal arm types avoid changing unification. An identity conversion keeps an already-known value and has no element marks to lift. A deleted duplicate entry cannot contribute a key, value, mark, error, or dependency to the surviving entry. An explicit conversion uses the same primitive conversion as the receiving context; in a conditional, two non-null constant arms must unify to string. This avoids relying on a type observed for one input or changing numeric bounds on an unknown result.

These guards leave out cases such as `tolist(var.items)` (element marks can move to the whole list) and `lookup` with a marked fallback. Rewrites preserve grouping and do not delete comments. There are no automatic repairs for range mismatches, default/nullable combinations, or other decisions about intent.

The command reanalyzes candidate edits together in memory, also in each root that calls the module, there with its cases. It skips a repair that causes an error in one of them, or that cannot be checked in one of them. If the only remaining problems are newly revealed errors with safe name repairs, it tries those repairs in the same batch, including across local modules. It accepts the batch only once each targeted finding is gone and no new error, including one covered by an inline suppression, remains compared with the original analysis. Conflicts and unverified edits are skipped. An insertion conflicts with another edit at the same start or inside its replaced bytes; adjacent edit boundaries otherwise do not conflict. Each skipped edit is reported once, with the code and location in the attempted text if it would reveal an error. Analysis is bounded, so review skipped edits and run it again after applying changes. Writing checks that source bytes have not changed and replaces each file separately; it is not a transaction across all files.

## Comparing input validation with provider constraints

tfck can compare input validation with a catalog, the limits in a schema's descriptions, a live provider, or a combination. A catalog can declare an inclusive integer range or allowed string values for a resource argument. tfck follows direct variable assignments and supported projections of `each.value` from a map of objects. For the latter, it recognizes an unfiltered `alltrue([for item in values(var.items) : ...])` validation or a comprehension over the map itself.

- **TFCK_RANGE** reports an explicit integer endpoint beyond the provider's range. For example, `var.delay >= 0 && var.delay <= 1200` allows values above a provider maximum of 900. Adding another validation with `var.delay < 901` closes this gap. Integer guards such as `floor(var.delay) == var.delay` are supported.
- **TFCK_ENUM** reports a string explicitly allowed by a validation and excluded by the provider enumeration. Supported forms include `contains(["small","large"],var.size)` and equality alternatives joined with `||`.

These checks intersect supported validations for the same input. For an integer range, only an explicit lower endpoint below the provider minimum or an explicit upper endpoint above its maximum triggers a catalog warning. They skip impossible intersections, unsupported conditions, explicit inputs, sensitive or ephemeral inputs and concrete mode. Fractional bounds and general logical implications are outside their scope. The warning points to the validation and links the provider assignment as related evidence.

**TFCK_VALUE** warns about a written value that can reach an argument that does not accept it, even though the argument itself is unknown. In `port = var.internal ? 8080 : 70000` the second arm is wrong whichever input a caller gives. tfck follows the arms of conditionals, entries of maps indexed by an input, the default of `lookup`, the fallbacks of `try`, arguments of `coalesce`, defaults of inputs, locals and module arguments, and it covers nested blocks. It compares these values with the type of the argument, as in `port = try(var.ports["web"], "none")`, a catalog, the limits in schema descriptions and, for arguments outside nested blocks, the live provider. An arm that the validations of its inputs rule out is not followed. A choice made by an input that also decides `count`, `for_each` or a dynamic block is skipped, because the value may belong to a case without instances. So is an input that the condition itself inspects, other than for null. Validations follow the same path: they are combined with those of the module inputs that a value passes through. It also warns about the ID of another kind of resource, as in `subnet_id = aws_vpc.main.id`: the provider has a type `aws_subnet`, which the argument is named after, and the name of the given type has no word in common with it.

With `--provider-validation rpc`, tfck tries the explicit integer endpoints and up to 16 allowed string literals in lexical order. Each probe replaces just the argument under test; other arguments, including unknown values, stay unchanged. A probe warns only when it completes without cancellation and the provider reports an error on that exact argument that was not present in the completed baseline. The warning can show the rejected value, provider message and matching catalog constraint. RPC details follow the same privacy rules as other provider findings. A catalog and RPC rejection of the same witness produce one warning. Each provider source, resource type, argument, witness and validation span is tried once per analysis, so probes do not cover every instance context.

## Redundant fallbacks

The expression walker uses facts about runtime errors, type and nullability. It does not invoke functions to test whether a fallback is selected. Redundancy checks skip scoped comprehension bodies; the hidden-attribute check uses the types of their loop bindings.

| Diagnostic | Condition | Example |
| --- | --- | --- |
| TFCK_TRY | An argument is safe, so subsequent arguments cannot be selected | `try(null, "default")` returns null |
| TFCK_CAN | The argument resolves without a dynamic error, including when null | `can(var.optional)` |
| TFCK_COALESCE | A non-null, nonempty first value wins and later arguments are safe and have the same primitive type | `coalesce("fixed", "fallback")`. In a module, a nullable input proves nothing, since another call can pass null |
| TFCK_COALESCELIST | A tuple has a known length, proving that an empty argument is skipped or a nonempty argument wins | `coalescelist([], ["fixed"])` |
| TFCK_LOOKUP | A non-null object already declares the requested key | `lookup({a=1}, "a", 0)` |
| TFCK_HIDDEN_ATTRIBUTE | `try`, `can`, or a literal-key `lookup` probes for an attribute an exact object type cannot have | `try(var.owner.nmae, null)` when the type declares only `name` |
| TFCK_NULL_BRANCH | A null comparison cannot select one branch | `var.n == null ? 0 : var.n` when `nullable = false` |
| TFCK_CONVERSION | The input already has the requested primitive or collection type | `tolist(var.items)` for `list(string)` |

A nullable value can be evaluated safely. Dereferencing it may still fail. Use an explicit null comparison if null should select the default. String `coalesce` also skips empty strings. Unknown map keys and conversions that change element types need separate reasoning. Treat these warnings as review prompts because transformations can change evaluation order, sensitivity propagation, or the result type.

A condition such as `var.config != null ? try(var.config.name, "default") : "off"` establishes that `var.config` is non-null only in the first branch. If its declared object type contains `name`, the attribute access succeeds even when the attribute itself is null. The reverse comparison establishes the same fact in the second branch. Branch facts are discarded before visiting sibling expressions. The analyzer avoids reporting an unreachable null branch solely because concrete mode selected an overridable default. Root fallback advice also does not use an omitted input's selected default, including through local aliases. An individual `each.value` does not prove that a fallback is redundant for other instances.

For a declared optional object key, input conversion supplies either the configured value, a default, or null. In each case a subsequent `lookup` on that key returns the supplied value. tfck requires a proven non-null object and a literal key before warning.

**TFCK_NULL_USE** warns when a null that is visible in the configuration reaches an operation that fails on null, for example if a caller passes `on = null` to a module with `count = var.on ? 1 : 0`. The null can be written in a conditional arm, as the default of `lookup` or a fallback of `try`, or come from an `optional` attribute without a default. A default of the receiving input does not help, because Terraform applies it only if the argument is omitted; `nullable = false` does. Values that also decide `count`, `for_each` or the surrounding condition are taken to be guarded.

Strict symbolic mode also reports it when an operation may consume a nullable variable where a non-null value is expected. Treat this as a contract review. Nullability alone does not establish that the problematic path executes.

## Hidden attributes and implicit conversions

**TFCK_HIDDEN_ATTRIBUTE** is a warning in both profiles. It points to the missing attribute or literal key and suggests the closest declared name when one is close. An object type constraint is exact because conversion drops extra attributes. Local values, unexpanded module outputs, `each.value`, and comprehension bindings can also carry a proven shape. The rule skips `any`, maps, decoded JSON, conditionals with different object shapes, and heterogeneous iteration bindings rather than assuming a shape from one instance.

**TFCK_COERCE** warns about a number that loses digits when it becomes a string: `engine_version = 1.10` sets "1.1". A quoted number or boolean, as in `timeout = "300"`, works as written and is only shown with `--level info`. The strict profile adds other implicit primitive conversions on `count`, input assignments (including module arguments), top-level provider arguments with a known schema, and conditional arms with different primitive types. For example, `count = "1"` converts a string to a number, and `var.enabled ? 123 : "x"` converts `123` to a string. The diagnostic lists the source and destination types. It skips null, unknown dynamic types, explicit `tostring`/`tonumber`/`tobool`, and number-to-string template interpolation.

**TFCK_DUPLICATE_KEY** and **TFCK_EXTRA** are warnings in compatible mode and errors in strict mode. Terraform keeps the last duplicate literal key and discards extra keys when converting to a declared object type. `TFCK_EXTRA` points to the discarded key, including in nested object literals, and suggests a close declared name when available.

## When a fallback cannot help

- A single-argument `try` has no recovery expression. A later safe argument also makes subsequent choices unreachable, as in `try(tonumber("invalid"), "ok", "unused")`.
- `coalesce(var.name, "")` cannot return its fallback. Terraform skips both empty strings and null values. If the input is empty or null, the call fails. The rule recognizes tails composed entirely of literal nulls and empty strings.
- `can(lookup(var.labels, "key", "default"))` succeeds for a missing key if the map is non-null, the key is valid and the fallback has the map element type. tfck only warns when argument evaluation is safe. A nullable map or a potentially failing default conversion prevents this inference.

## Examples in Markdown

`tfck docs/queue.md` or `tfck 'docs/**/*.md'` checks the blocks marked `hcl`, `terraform` or `tf` in pages that a command names, such as the documentation of a provider or the README of a module. Each block is analyzed by itself, without the files around it. Positions are those in the page.

The question is whether what an example writes is still right, not whether the example is complete. tfck reports syntax errors, types, arguments and attributes that do not exist, wrong types, values outside fixed lists and deprecated parts. It says nothing about missing arguments and blocks, or about modules that are not installed. Blocks without any Terraform block, and lines with nothing but `...`, are skipped.

- A variable, resource or data source that nothing on the page declares is a warning. tfck assumes that it exists with the type of the provider, so `aws_vpc.main.idd` is still an error.
- A call such as `file("policy.json")` is a warning, and what it returns is unknown.
- A value that breaks a pattern, format or length is a warning, as is a wrong value with `example` in it, because examples contain placeholders.

Use `--level error` to hide the warnings. Pages about upgrades show old code on purpose, so leave them out. An example needs no `required_providers`. One of these selects the provider:

| Option | Schema |
| --- | --- |
| `--provider acme/acme@1.2.3` | Of a published version, or of the newest without `@`. tfck reads it once from the registry, without the `terraform` command, and keeps it, so that `--offline` works for an exact version afterwards |
| `--provider-bin ./terraform-provider-acme` | Of a local build. tfck starts it, reads the schema and stops it. The source address is the one that the pages give for `acme`, or `ADDRESS=FILE` |
| `--schema FILE` | The output of `terraform providers schema -json` |
| none | Of the lockfile in the current directory, or the newest cached version |

Without a page, as in `tfck --provider acme/acme@1.2.3`, tfck downloads the source of that release from GitHub and checks the pages in its `docs` or `website/docs` directory. This needs a provider in the public registry. With several providers, the pages are those of the first.

To read a schema, tfck starts the provider once. It compares the package with the checksum that the registry gives over HTTPS, and does not check the signature of the publisher. Registries that need credentials are not supported; use `--schema` for their providers.

`--provider` and `--provider-bin` can be repeated and combined, such as for examples that also use `hashicorp/random`. They replace the lockfile of the current directory. A schema does not contain the validation functions of a provider, so values outside a list are found only if the limits of that published version were read with `tfck init --provider-source`.

## Limits

These rules skip expanded argument lists and do not infer arbitrary implications from dynamic keys or nested logical expressions. Guard reasoning handles a direct equality or inequality against null and carries its non-null fact to direct object attributes. It does not narrow a whole module or assume that an indexed map member exists. Only the [opt-in subset](#automatic-fixes) of fallback warnings has rewrites; in general, fallbacks can influence type conversion, evaluation and value marks.

## Compatibility probes

The provider-free checks in `internal/analysis/fallback_compat_test.go` record outcomes of Terraform, which are the same in 1.15 and 1.17. The distinction between a static error and a dynamic failure matters for the CLI exit status.

| Expression | Oracle result |
| --- | --- |
| `try(var.missing, 1)` or `can(var.missing)` with no declaration | Validation fails because the name is undeclared |
| `try(null, 1)` | null |
| `try(1)` | 1 |
| `can(null)` | true |
| `coalesce(null, "")` | Function error |
| `can(coalesce(null, ""))` | false |
| `lookup({a=null}, "a", "missing")` | null |

The oracle also accepts `nullable` written as a convertible constant string. With an explicit null from a variable file, `"false"` and `"0"` select the declared default, while `"true"` and `"1"` retain the null. The unquoted numbers 0 and 1, uppercase `"FALSE"`, trailing whitespace and a null flag fail validation. Use native booleans for clarity.

## Module call sites

Local sources beginning with `./` or `../` are resolved relative to the caller. Local module errors and advice are reported at the original, root-relative location, even when the source directory is outside the analysis root.

Reading an output pulls in the inputs and declarations that output uses. A caller can feed an independent output back into another input without creating a cycle. `count`, `for_each`, and `depends_on` apply to the whole call. tfck still reports **TFCK_CYCLE** for a circular value or ordering dependency and checks declarations that no output references.

A successfully analyzed single module call exports its declared outputs as attributes. For a declared output named `owner`, a caller's `try(module.worker.owner, "unknown")` returns the output even when the value is null. Likewise, `can(module.worker.owner)` cannot distinguish a null output from a populated one. These warnings refer to the caller. Warnings for fallback logic in the child still refer to its own expressions.

Output existence and value precision are independent. For unknown input objects, a child may prove that reading an optional attribute is safe while the caller still receives an unknown result. A nullable optional field can still produce `maybe_null` through `try`. The result of `can` is a non-null boolean whose value can be unknown. The direct-output rule skips unresolved modules, names absent from the output object and calls with `count` or `for_each`. A particular index or instance key might not exist.

## Provider configurations

**TFCK_PROVIDER** also reports a `provider` argument or a `providers` entry that names an alias without a configuration in the module, and a module call that omits an alias from the `configuration_aliases` of the called module.

## Provider versions

**TFCK_VERSION** reports requirements that `terraform init` cannot satisfy, across the root and every module that tfck can read. With a `.terraform.lock.hcl`, each `required_providers` constraint must allow the locked version. Without a locked version, the constraints of all modules must have a version in common; whether that version was ever published is not checked. Prereleases are left to Terraform.

## Comparison with a base revision

`tfck DIR --base REV` also compares the root with its merge base with REV. The old configuration comes from Git; no state is read, so tfck cannot know whether an object exists, and every finding is a warning.

- **TFCK_UNMOVED** reports a resource or module call that is gone while a new one looks like the same object: the same type and name in another module, or a similar body in the same module. Without a `moved` block the plan destroys and creates it. It also reports a change to or from `for_each`, which changes every instance key. Terraform itself moves a single instance to index 0. A plain removal is not reported.
- **TFCK_INTERFACE** applies to modules without a backend or provider configuration, since those have callers elsewhere. It reports removed inputs and outputs, new or newly required inputs without a default, and input types that no longer accept a value of the old type. Callers in the same repository are checked directly: `tfck affected` lists their roots.

Installed modules are not compared, because the base revision has no installation.

- **TFCK_REPLACE** warns about a changed argument that the provider can only apply by destroying the object and creating another, such as the name of a database. With `prevent_destroy = true` it says that the plan fails instead. It compares known values, and templates that differ only in their literal parts. It repeats the comparison for each variable file that both revisions contain, or for the defaults without such files, and names the file: `when using envs/prod.tfvars`. Arguments under `ignore_changes`, new arguments and values that remain unknown are skipped. Arguments inside a nested block are compared if both revisions write exactly one block of that type, since several could have changed places, and none is dynamic.

- **TFCK_PROVIDER_DEFAULT** warns when the lockfile selects another version of a provider and that version has a different default for an argument that a resource leaves out. The configuration stays the same, but the next plan updates or replaces the object: AWS provider 6, for example, changes `publicly_accessible` of `aws_redshift_cluster` from true to false. Setting the old value keeps the object as it is. An argument set to an unknown value, and a default that is only added or removed, are skipped.

Neither fact is in a provider's schema. `tfck init DIR --provider-source --base REV` therefore downloads the source of each locked provider of the public registry from GitHub, at the versions locked now and at REV, and records the arguments declared with `ForceNew: true` or `RequiresReplace()` and the literal defaults. It parses the source and does not build or run it. Without this step the two checks do not run; without `--base` only the current versions are read, which is enough for **TFCK_REPLACE**. This includes the arguments of nested blocks. Replacements that depend on values, computed defaults, and declarations in a form that tfck does not recognize are not reported.

## Limits from provider source

The same step, `tfck init DIR --provider-source`, records what the source says about values of resources, data sources and provider configurations, which the schema leaves out: `StringInSlice`, `IntBetween`, `IntAtLeast`, `IntAtMost`, `IntInSlice`, `FloatBetween`, `StringLenBetween`, `StringMatch`, alternatives of these, port numbers, and formats such as JSON, IP addresses, networks, ARNs, Azure resource IDs and times, their counterparts for the plugin framework, validators that a provider writes for it, and its custom types that list their values, also for the elements of a list or set, in nested blocks and through helpers of the provider that pass a value on or compare it with a pattern or a length, the number of nested blocks that the framework requires or permits, which its schemas do not show, and `ConflictsWith`, `ExactlyOneOf`, `AtLeastOneOf` and `RequiredWith` between arguments and blocks at the same level, including inside nested objects. The framework declares these in argument, block and object validators or in top-level `ConfigValidators`. For the older SDK, nested groups are read only when every enclosing list block permits at most one item. From then on every run uses them without starting the provider:

- a known value or combination that the provider rejects is an error, **TFCK-V007**. This includes a fraction for an integer and a list of plain values with too few or too many items;
- a reference to another argument that can never fit is a **TFCK_VALUE** warning, such as `role_arn = aws_iam_role.a.name`, whose permitted characters do not include the colon of an ARN, or a name where an Azure resource ID with its slashes belongs, or the ID of another kind of Azure resource, also through locals and modules;
- a value that some input leads to is a **TFCK_VALUE** warning, and a validation that permits too much a **TFCK_RANGE** or **TFCK_ENUM** warning.

Durations in `timeouts`, such as `create = "30m"`, are checked without this step, since both SDKs demand the same format of every provider. For resources of the older SDK, `terraform validate` accepts `create = "30"`, and the plan fails.

A live provider and a reviewed catalog take precedence. Validators that tfck does not recognize are left out. Enumerations of another package, such as a cloud SDK, are read from the module proxy of Go at the version that the provider requires. Unknown values never defer these checks.

## Checks between roots

If tfck analyzes several root modules, as in `tfck envs`, it also compares them.

- **TFCK_BACKEND** warns when two roots select the same state object, and reports a read of a `terraform_remote_state` output that the producing root does not declare. Roots are matched by literal backend settings for `s3`, `gcs`, `azurerm`, `http`, `consul`, `cos`, `oss` and `kubernetes`. Settings passed with `-backend-config` cannot be seen, and a partial configuration is not matched.

**TFCK_LOCK** warns about a locked provider with a single `h1:` hash and no `zh:` hashes. Only one platform can install it.

## Installed modules

After `tfck init` or `terraform init`, tfck reads registry and Git modules through `modules.json` in `.terraform/tfck/modules` or `.terraform/modules`. Their relative calls can resolve siblings but cannot leave the analysis root. The recorded source must match the call, and the installed version must satisfy its `version` constraint. Otherwise **TFCK_MODULE** stays deferred, because findings about stale code would mislead. Errors and deferred checks inside an installed module are reported. Advice about its style or intent is not, because the caller cannot edit it; **TFCK_APPLY_KEYS** is kept, since the caller's arguments can cause and resolve it.

## State migration and import blocks

- **TFCK_MOVED** reports a source that still exists, identical source and destination addresses, conflicting moves, or a cycle. Missing destinations and identical duplicate statements are allowed. Chains and moves between whole addresses and indexed instances are checked using Terraform's distinction between a declaration and an instance. Independent rekeys of the same resource are not a cycle. Cross-resource type compatibility depends on the provider and state and is not checked. A source type that the provider does not have, but that resembles one it has, is a warning: Terraform ignores such a block without a message.
- **TFCK_REMOVED** requires an unindexed managed resource or module address that is no longer declared. A declaration with zero instances still counts as declared. It warns about a misspelled type in the same way.
- **TFCK_IMPORT** checks that the root import targets a declared managed resource instance, including in a child module, and has exactly one of `id` or `identity`. An ID must convert to a nonempty string. A resource can have only one import block, and one ID given to two resources of the same type is a warning. The format of an ID and the existence of the object are not checked, because a provider may call its service to answer. An identity must match the provider's identity schema when available. A missing root target can be generated by Terraform with `plan -generate-config-out` where supported; a normal plan requires the declaration. Terraform executes import blocks declared in child modules only since 1.16, so a missing target there is a warning. Import `for_each` can iterate tuples and other collections in addition to maps and sets; bindings are checked against the destination's actual instance keys. In JSON, use a JSON collection or a single interpolation that returns a collection, not a plain string containing HCL.
- Unknown instance keys, unavailable modules and unavailable identity schemas leave reason-specific **TFCK_SCOPE** findings. tfck does not use state, generate configuration, or read the object to import.

## Provider blocks, checks and provisioners

Nonempty provider configurations are checked against the selected provider schema. Empty and alias-only configurations are allowed, as in `terraform validate`; they may use provider defaults. An explicitly supplied null is passed through to live validation. Cached source facts also check recognized provider-specific conflicts and value limits, including in nested and dynamic blocks. Offline validation leaves **TFCK_SCOPE** deferred if the selected version's facts are missing, its configuration schema could not be identified in source, or a configured argument has a validator tfck could not read. The finding names those arguments when known. Opt-in RPC validation sends unknown values unchanged and never calls Configure. Each alias is checked at the block that owns it, including when it is passed to a child.

Provider function calls use the declared signature for argument checking and return type inference. tfck does not execute the function. Missing signatures defer validation; with a schema, `try` and `can` can catch call errors as in Terraform. A `check` data source uses the same provider schema and validation RPC as ordinary data sources but is visible only within its check.

**TFCK_PROVISIONER** and **TFCK_CONNECTION** check argument names and types for `local-exec`, `remote-exec`, `file`, and connections used by a provisioner. The remote and file provisioners also check mutually exclusive alternatives. Connection checks use Terraform's common SSH and WinRM schema without attempting a connection. Removed provisioners (`chef`, `habitat`, `puppet`, and `salt-masterless`) report an error. Other unknown provisioner types remain deferred.

## Resources and modules without instances

Terraform validates the body of a resource, data source, action or called module once even if `count` is 0 or `for_each` is empty. tfck does the same, in both modes: constants and locals built only from constants have values, while inputs, instance keys and other resources are unknown. `length = "abc"` is an error there, but `length = var.length` is not, whatever the value of the input. Inside a `dynamic` block with unknown elements only argument names and required arguments are checked. Conditions are evaluated, but a false one is not reported.

## Actions

Terraform action declarations are checked in native HCL and JSON. tfck checks expansion, provider references, action configuration references, and the configuration shape when the provider supplies a schema. A missing action schema produces **TFCK_SCOPE**. A lifecycle `action_trigger` that references an undeclared action, or an instance that `count` or `for_each` does not create, produces **TFCK_REFERENCE**. Terraform rejects a missing instance on every plan, whether or not the event happens. Unknown keys are not reported. tfck does not invoke actions or check their runtime behavior.

## Runtime-owned values

`lifecycle.ignore_changes` paths are relative to the resource. They are not declaration references, even when the resource expands to zero instances. Unquoted input type shorthands `list` and `map` mean `list(any)` and `map(any)`; quoted legacy type declarations in native HCL remain errors.

An explicit null for an optional computed argument means the same as omitting it: the result is unknown until apply, not null.

A configured nested block may not contain its computed output fields yet. When the block cannot be converted to the provider's result type, tfck keeps its configured fields and fills missing computed fields with typed unknowns. Sensitivity and ephemeral marks are preserved, and configuration checks still run.

## Input recovery and provider selection

- Concrete mode reads `TF_VAR_name` for declared root variables only, matching the name and prefix exactly. All variable files take precedence. Symbolic mode ignores `TF_VAR_*`, including when the editor previews input files without concrete mode selected.
- As in Terraform, untyped variables and primitive types read the text literally, including empty strings. `number` and `bool` then convert the literal string. Explicit `any` and collection or structural types parse a constant HCL expression; an empty value is not an expression. Undeclared names are ignored. Invalid inputs report an error at the variable header and name the environment variable, not its value.
- A selected environment input does not mark the value sensitive or change how expressions and instance keys evaluate. To avoid disclosing values through computed keys or provider text, tfck conservatively withholds value-derived details and trace shapes across that analysis, including for unrelated resources. Source names and diagnostic codes remain visible.
- A failed single-input validation points to the actual assignment and links the condition. A condition using other inputs stays at the condition.
- If a configured input disappears while editing, the editor emits `TFCK_INPUT_UNAVAILABLE` and preserves symbolic findings. The CLI returns exit 2 for a missing explicit input.
- A resource, data source, or ephemeral resource uses the local name and optional alias from `provider`, or the name before the first underscore in its type. Each module maps local names through `required_providers` (otherwise `hashicorp/NAME`), and a module call can remap configurations with `providers`. Terraform's built-in provider is `terraform.io/builtin/terraform`.
- **TFCK_SCHEMA** is deferred and names the selected source when its schema is unavailable. The message explains how to fill the schema cache or pass a snapshot. tfck does not check against a schema known to belong to a different source, even if it exports the same type. Ephemeral resource values are redacted, including when the number of instances is unknown.
- A conflicting locked provider version causes `TFCK-V011` and defers checks from the stale catalog. Independent schema and RPC checks continue. For a direct constraint query, `tfck constraints TYPE.FIELD --root DIR --catalog FILE` returns exit 2 when the selected catalog is unavailable.

## All codes

[Diagnostic codes](codes.md) lists every code with its usual level and repair, and `tfck docs CODE` prints what this documentation says about one. Two of them only say that a check was not finished: **TFCK_LIMIT** is deferred if an expansion is too large, or there are too many [cases](#cases), to analyze all of it, and **TFCK-V009** if the live provider did not answer a validation request.
