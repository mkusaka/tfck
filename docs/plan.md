# tfck engineering plan

## Goal

Find configuration errors before planning, without state, credentials or backend initialization, and widen what can be known at that point. The main loop is an agent or a person running `tfck`, repairing the finding from the report alone, and running it again. The editor uses the same engine.

Two principles decide most trade-offs:

- **A check that was not performed is visible.** `deferred` means exactly that. An unknown input alone is not a reason to defer when a representative instance was checked.
- **Valid Terraform reports no error.** A false alarm on a published module costs more than a missed finding.

## Status

| Capability | State | Where |
| --- | --- | --- |
| Type inference through locals, objects, comprehensions, `for_each`, `count`, dynamic blocks and local modules | Done | [Architecture](architecture.md) |
| Attribute and reference typos, including those hidden by `try`, `can` and `lookup` | Done | [Rules](rules.md) |
| Nullability, unreachable fallbacks, implicit conversions, duplicate and extra keys | Done | [Nullability](nullability.md), [rules](rules.md) |
| Instance keys or counts that are only known after apply | Done | [Rules](rules.md) |
| Language-level errors: sensitive and ephemeral values, arguments of language blocks, constant-only arguments, `ignore_changes` paths | Done; the remaining gaps are listed below | [Rules](rules.md) |
| Installation of modules and providers without reading state (`tfck init`) | Done | [README](../README.md#start) |
| The body of resources and modules without instances | Done | [Rules](rules.md#resources-and-modules-without-instances) |
| Local modules outside the root and installed modules | Done | [Rules](rules.md#installed-modules) |
| Provider upgrades: a changed lockfile makes its root affected, and the new schema shows removed and deprecated arguments | Done | [README](../README.md#pull-requests) |
| Validation by the real provider, discovered from an initialized root, verified against the lockfile and selected by source address | Done, opt-in | [Provider notes](../internal/provider/README.md) |
| Cached schemas for static CLI and editor diagnostics, also without a lockfile | Done | [Provider notes](../internal/provider/README.md#schema-cache) |
| Input validation that permits what the provider rejects, without a catalog | Done for integer endpoints and string enumerations | [Rules](rules.md) |
| Limits, replacements and defaults from the source of a provider | Done; of the plugin framework validators of one text or number, of the elements and the length of a list, of the number of blocks, and of argument combinations at the top level and inside nested objects | [Rules](rules.md#limits-from-provider-source) |
| Finding, renaming, moving and deleting code with all references | Done | [Query](query.md) |
| Support for coding agents: a skill, explanations by code, repairs in JSON | Done | [README](../README.md#coding-agents) |
| Expected and actual values, suggestions and provider text in reports, with redaction | Done | [Report schema](diagnostics.schema.json) |
| Validation of moved, removed and import targets, provider blocks and functions, check data sources, and built-in provisioners and connections | Done for configuration-only checks; unavailable schemas and runtime-only checks are deferred | [Rules](rules.md#state-migration-and-import-blocks) |
| Editor diagnostics including cases, provider validation, quick fixes, hover, completion of references and arguments, navigation, rename | Done | [Editor notes](../internal/lsp/README.md) |
| Affected root modules and a GitHub action with annotations | Done | [README](../README.md#pull-requests) |
| Provider versions that conflict between modules or with the lockfile | Done | [Rules](rules.md#provider-versions) |
| Comparisons, lookups and defaults that contradict a type or validation | Done | [Rules](rules.md#comparisons-and-permitted-values) |
| Inputs analyzed case by case: booleans, permitted strings and variable files | Done | [Rules](rules.md#cases) |
| `terraform test` files: references, types and decidable assertions | Done; mocked values are not checked against schemas | [Rules](rules.md#test-files) |
| Renames, instance keys and module interfaces compared with a base revision | Done | [Rules](rules.md#comparison-with-a-base-revision) |
| Shared state, remote state outputs and lockfile platforms | Done for literal backend settings | [Rules](rules.md#checks-between-roots) |
| Unused variables, locals, data sources, module inputs and outputs, and modules | Done, as information | [Rules](rules.md#unused-code) |
| Rule levels (`off`, `warn`, `error`) in `.tfck.hcl` | Done | [Rules](rules.md#rule-levels) |
| Inline suppression of a finding, with a warning for stale comments | Done | [Rules](rules.md#inline-suppressions) |
| Variable files, and `TF_VAR_` inputs that are never displayed | Done, concrete mode | [Rules](rules.md#input-recovery-and-provider-selection) |
| Automatic fixes, verified by analyzing the result again | Done for names, opt-in for rewrites; range mismatches, null and default combinations and removed resources stay manual | [Rules](rules.md#automatic-fixes) |
| 119 built-in functions compared with Terraform 1.15 and 1.17 | Done, six are runtime-dependent | [Function notes](../internal/builtin/README.md) |
| Reproducible archives for six targets | Done | [Release process](release.md) |

## Next

Before building a check, count how often its pattern occurs: in 390 distinct public modules, 336 conditions depend on two or more boolean inputs, which led to the cases of two inputs, and 9 expressions calculate with a number input, seven of them copies of one line, so ranges are not carried through arithmetic. Of generated expressions that fail for some combination of up to three inputs, tfck finds 95%. Cases of three inputs, also across locals, found nothing new in 392 public modules.

An SMT solver was considered for 348 public modules. Of 23,796 conditions of conditional expressions, 93% compare single inputs or paths with constants, which a finite number of cases decides. Of 32 warnings that depend on the path to a value, 4 were [false](false-alarms.md): the `count` of the resource ruled the value out, the other arms of the conditional did, or, twice, the same `can(...)` stood on both sides of a module call. `paths.go` now keeps the conditions on the way to a value and rules it out if they fail for every value of one input, or for both answers to one repeated question. That removed the four and changed nothing else. As additional cases, each constant that a module compares an input with, and another value, added nine findings. Null and empty values added about 14,000, nearly all about inputs that nobody means to pass. So consider a solver only for findings that this leaves wrong.

Provisioners other than the built-in ones stay deferred: whether their plugin is installed depends on the machine, not on the configuration.

### Wider checks that need no state

Checks should follow from the language, a schema or the provider itself. Rules that need a maintained list for one cloud are out of scope, such as which names must be unique. A schema records no uniqueness.

No check may touch a real resource or need a sandbox. A provider is asked only for its schema and to validate configuration, as in `terraform validate`; tfck never configures it. That rules out importing, planning and reading through a provider, although some providers answer such requests without a configuration.

Forced replacement cannot be read from a schema, only from a plan or the provider's source. Against the definitions in built providers, the source reader made no wrong claim for the SDK resources of AWS 6.75.0 and Google 8.12.0 (3,199 and 4,848 arguments) and found 98% and 83% of them. For Azure 5.16.0, compared with offline plans of 500 resource types, it found 74%, also without a wrong claim. Of the defaults it read, all 7,519 for AWS were right, including 6,935 arguments without one, and 9,816 of 9,818 for Google. Resources written with the newer plugin framework were not measured.

Considered and not built: planning with mocked providers (`terraform test` and `mock_provider`) finds real planning errors without state or credentials, but 5 of 18 valid public examples failed only because of made-up values such as ARNs and JSON policies. It needs a way to tell those apart first.

**Terraform versions.** CI compares with 1.17.3 and with 1.15.0, the oldest supported version. Their own test configurations and the generated ones showed no difference that tfck has to know, apart from newer syntax and `import` blocks in modules, which do nothing before 1.16. Move the newer version with each minor release, and the older one when it leaves support.

## Decisions

- **Go**, for the public HCL, cty and provider ecosystem. Terraform internal packages are not used. Missing semantics are reimplemented from observable behavior and public specifications.
- **Running a provider is an explicit choice.** It executes third-party code. Discovery accepts only a package whose `h1:` hash is in the lockfile. Static analysis stays the default everywhere, including the editor.
- **Reports show ordinary values and hide marked ones.** An earlier version withheld every value, which left a reader unable to repair a finding from the report. If any value of a resource is sensitive, ephemeral or write-only, its provider text and rejected value are withheld as a whole, because the provider sees the unmarked configuration and may quote any part of it. The debug trace still contains no values.
- **An error in an instance of unknown count is an error.** It has `possible` certainty, since the instance may not exist, but every existing instance would fail.
- **Ask the provider instead of maintaining constraint lists.** Its schema, its source and its validation request all say what it accepts. Reading the source was first dropped in favor of the live validator, and added later: it needs no running provider, and it is the only place that says which change replaces a resource. What the reader does not recognize is left out. Catalogs remain for rules that none of these states.
- **Cases instead of value propagation.** Repeating the analysis per permitted value reuses every existing rule through locals, modules and providers. Tracking value sets through each kind of expression would have to be built and proven for each one.
- **Findings about installed modules are limited to errors and unchecked parts.** The reader cannot edit that code, so advice about its style or intent is dropped.
- **A stale installation is not analyzed.** If the recorded source or version no longer matches the call, the module stays deferred until `tfck init` runs again.
- **Small decisions are pure functions with proven contracts.** Parsing, inference and transport are covered by tests instead.

## Evidence

### Verification

- Run `go test ./...`, `go vet ./...` and `go test -race -shuffle=on ./...` on a runner with a C compiler for the race detector. `bash scripts/fuzz.sh SECONDS` runs each fuzz target for a while.
- Run `TFCK_CROSSCHECK=100 sh scripts/differential.sh` and `TFCK_CRASH_FOR=10m go test ./internal/crosscheck -run TestCrash` for a longer search, and set `TFCK_CROSSCHECK_SEED` to search elsewhere.
- Run `TFCK_PROPERTY_CASES=5000 go test ./internal/analysis -run '^TestSymbolicProperties$' -count=1 -v` for 20,000 generated modules across four logged seeds. Set `TFCK_TERRAFORM` to a Terraform 1.15 or newer executable to enable the comparisons with `terraform validate`, and `TFCK_TERRAFORM_TESTDATA` as well to include the test configurations of Terraform itself.
- Run `python3 scripts/mistakes.py` to compare the errors that Terraform and tfck find after a [mistake in a module](trials.md#injected-mistakes). `bash scripts/mistakes.sh COUNT SEED` does this with six public modules at fixed commits, and runs for each push to main. First it counts [what stays unchecked](trials.md#limits-for-each-push) in them.
- Run `bash scripts/oracle.sh hashicorp/aws cloudflare/cloudflare` to ask the current version of each provider about the limits that tfck reads from its source: it has to reject a value for each, and for each pattern also texts that almost match. This downloads the provider and its source, and needs no credentials. 13 providers rejected each of the 62,991 values that could be tried. A weekly workflow, and pushes that change how limits are read, repeat it for some of them and fail if they confirm far fewer.
- Run `bash scripts/prove.sh` and `bash scripts/mutate.sh`. The scripts count proved contracts and killed mutations. Proofs trust extraction, Gobra and its integer and slice models; they do not verify the callers' construction of those inputs.
- Run `python3 scripts/lsp_queue.py` and `python3 scripts/nullability.py`. Install the target Terraform version for the differential. The optional `python3 scripts/schema.py ./tfck` uses Python jsonschema 4.18 or newer and referencing.
- Run `golangci-lint run`. Its [configuration](../.golangci.yml) includes `modernize`, and leaves out the files that Gobra proves and the compressor copied from Go. `modernize -fix` by itself changes those too.
- Run `bash scripts/coverage.sh` to see which packages the fuzz targets and the tests over generated inputs reach.
- Run `bash scripts/performance.sh` on Linux for the latency and memory budgets. See [performance](architecture.md#performance) for measurements of real modules and for profiling.

| Evidence | Coverage and boundaries |
| --- | --- |
| [Gobra proofs](../internal/provider/README.md#proof-reproducibility) | Default and constraint decisions, length bounds, expansion and budget decisions, the spread of a change to calling modules, diagnostic certainty and exit precedence, provider package and RPC policies, edit conflicts and preserved byte gaps, editor byte ranges and UTF-16 column steps, and what a deletion may take besides the selected code. |
| [Mutation tests](../scripts/mutate.sh) | `internal/mutate` changes one condition or statement at a time and runs the tests that reach it. CI requires that the tests notice every change of the proven functions and of the small packages, apart from a counted number without an effect. For other packages it lists what no test notices. |
| [Crosschecks](../internal/crosscheck) | Generated configurations are compared with an equivalent form (parentheses, JSON, other files, unsaved text, renamed inputs, applied repairs) and with Terraform, and broken ones are given to every command and editor request, which must not crash, hang, give another result the second time or lose a reference or an object by an edit. Failures are reduced to a minimal configuration. CI runs a short search, and a separate workflow a longer one for each push to main, from a new seed. |
| Generated properties | Findings for one input value hold for random other inputs, a variable file gives the same errors as a concrete run, and override files equal a module merged by hand. A definite finding is checked at the same site with partial and complete sampled inputs; symbolic and concrete runs are compared with cached runs. Generated cases check redaction in diagnostic and trace formats and editor diagnostics, and compare whole-file splices with right-to-left edits. |
| Example tests and external checks | HCL parsing, refinement and instance selection, input precedence, cty conversions, root and symlink handling, token targeting and edit rebasing, editor rename and transport, provider path selection and live RPC. Unicode round trips are also fuzzed. These checks do not prove all paths or inputs. |

### Real modules

[Ways to find mistakes](methods.md) says which method fits which question.

[Trials](trials.md) on public modules measure false alarms and how much stays unchecked: 100 deferred findings on three pinned modules without providers, nearly all for missing schemas, and 4 with them.

### Hosted evidence

For each new commit run the [hosted evidence check](release.md) against that exact revision. Pending, skipped, cancelled, incomplete and stale evidence must not authorize a release. Performance budgets are enforced in the Linux compatibility job: 3 s for a cold run, 100 ms from an edit to hover and to full static diagnostics, and 512 MiB of memory on 10,000 declarations.

## History

Work after the first seven stages has been driven by three measures: how much of a real module stays unchecked, an [acceptance table](../cmd/tfck/acceptance_test.go) with one row per promise, and [false alarms](false-alarms.md). Older plans and measurements are in the Git history of this file.
