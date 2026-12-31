# tfck engineering plan

## Goal

Find configuration errors before planning, without state, credentials or backend initialization, and widen what can be known at that point. The main loop is an agent or a person running `diagnose`, repairing the finding from the report alone, and running it again. The editor uses the same engine.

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
| Local modules outside the root and installed modules | Done | [Rules](rules.md#installed-modules) |
| Provider upgrades: a changed lockfile makes its root affected, and the new schema shows removed and deprecated arguments | Done | [README](../README.md#pull-requests) |
| Validation by the real provider, discovered from an initialized root, verified against the lockfile and selected by source address | Done, opt-in | [Provider notes](../internal/provider/README.md) |
| Cached schemas for static CLI and editor diagnostics | Done | [Provider notes](../internal/provider/README.md#schema-cache) |
| Input validation that permits what the provider rejects, without a catalog | Done for integer endpoints and string enumerations | [Rules](rules.md) |
| Expected and actual values, suggestions and provider text in reports, with redaction | Done | [Report schema](diagnostics.schema.json) |
| Validation of moved, removed and import targets, provider blocks and functions, check data sources, and built-in provisioners and connections | Done for configuration-only checks; unavailable schemas and runtime-only checks are deferred | [Rules](rules.md#state-migration-and-import-blocks) |
| Editor diagnostics, provider validation, quick fixes, hover, completion, navigation, rename | Done | [Editor notes](../internal/lsp/README.md) |
| Affected root modules and a GitHub action with annotations | Done | [README](../README.md#pull-requests) |
| Provider versions that conflict between modules or with the lockfile | Done | [Rules](rules.md#provider-versions) |
| Comparisons, lookups and defaults that contradict a type or validation | Done | [Rules](rules.md#comparisons-and-permitted-values) |
| Inputs analyzed case by case: booleans, permitted strings and variable files | Done | [Rules](rules.md#cases) |
| Rule levels (`off`, `warn`, `error`) in `.tfck.hcl` | Done | [Rules](rules.md#rule-levels) |
| Inline suppression of a finding, with a warning for stale comments | Done | [Rules](rules.md#inline-suppressions) |
| Variable files, and `TF_VAR_` inputs that are never displayed | Done, concrete mode | [Rules](rules.md#input-recovery-and-provider-selection) |
| Automatic fixes, verified by analyzing the result again | Done for names, opt-in for value-preserving rewrites | [Rules](rules.md#automatic-fixes) |
| 119 built-in functions compared with Terraform 1.15.0 | Done, six are runtime-dependent | [Function notes](../internal/builtin/README.md) |
| Reproducible archives for six targets | Done | [Release process](release.md) |

## Next

In order. An item is done when its row is in the acceptance table.

1. **Test files.** `terraform test` files (`*.tftest.hcl`) are configuration too: 347 of them exist in the surveyed repositories. Check references to variables, outputs and earlier runs, the types of supplied variables, and the names and types in mocked resources.
2. **Editor.** Show cases in the language server, and complete provider arguments from the schema cache.
3. **More automatic fixes**, where the intent is certain, such as `var.names == []`. Range mismatches, null and default combinations and removed resources stay manual.
4. **Language-level gaps.** Terraform rejects these and tfck is still silent: full validation of module source addresses, experiments and language editions, action targets, provisioner plugins that are not installed, some invalid built-in references under `try` or `depends_on`, a `dynamic` block for a plain attribute, and nested values in resources without instances. `required_version` is left out on purpose, because tfck does not know which executable will run.
5. **Checks across revisions and roots.** See below.

### Wider checks that need no state

| Check | What it finds | What it needs |
| --- | --- | --- |
| Addresses compared with a base revision | A renamed or removed resource, or a switch between `count` and `for_each`, without a `moved` block: the plan would destroy and create it | Both revisions from Git |
| Module interface compared with a base revision | An input or output that callers in the same repository still use, removed or narrowed | Both revisions from Git |
| Backend settings across roots | Two roots that write the same state | Literal backend settings; partial configuration stays unchecked |
| `terraform_remote_state` outputs | A read of an output that the producing root does not declare | Producer in the same repository, matched by backend settings |
| Lockfile platforms | A provider with only `h1:` hashes of one platform, so `init` fails on another | The lockfile |
| Duplicate names | Two resources of one type with the same literal unique name, or `create_before_destroy` with a fixed name | A reviewed list of unique arguments, since schemas do not record uniqueness |
| Unused variables, locals and data sources | Dead configuration; 185 surveyed directories have an unused variable | Nothing, but it is advice and would be off by default |

The first two answer the most expensive questions of a review and fit `tfck affected`, which already compares revisions. Forced replacement cannot be read from a schema. The provider reports it only while planning against a prior object.

Considered and not built: planning with mocked providers (`terraform test` and `mock_provider`) finds real planning errors without state or credentials, but 5 of 18 valid public examples failed only because of made-up values such as ARNs and JSON policies. It needs a way to tell those apart first.

Open questions: whether the compatibility target should move beyond Terraform 1.15.0.

## Decisions

- **Go**, for the public HCL, cty and provider ecosystem. Terraform internal packages are not used. Missing semantics are reimplemented from observable behavior and public specifications.
- **Running a provider is an explicit choice.** It executes third-party code. Discovery accepts only a package whose `h1:` hash is in the lockfile. Static analysis stays the default everywhere, including the editor.
- **Reports show ordinary values and hide marked ones.** An earlier version withheld every value, which left a reader unable to repair a finding from the report. If any value of a resource is sensitive, ephemeral or write-only, its provider text and rejected value are withheld as a whole, because the provider sees the unmarked configuration and may quote any part of it. The debug trace still contains no values.
- **An error in an instance of unknown count is an error.** It has `possible` certainty, since the instance may not exist, but every existing instance would fail.
- **Ask the provider instead of maintaining constraint lists.** Catalogs remain for offline use. Extracting validators from provider source was considered and dropped, because probing the live validator covers the same cases without a list to maintain.
- **Cases instead of value propagation.** Repeating the analysis per permitted value reuses every existing rule through locals, modules and providers. Tracking value sets through each kind of expression would have to be built and proven for each one.
- **Findings about installed modules are limited to errors and unchecked parts.** The reader cannot edit that code, so advice about its style or intent is dropped.
- **A stale installation is not analyzed.** If the recorded source or version no longer matches the call, the module stays deferred until `tfck init` runs again.
- **Small decisions are pure functions with proven contracts.** Parsing, inference and transport are covered by tests instead.

## Evidence

### Verification

- Run `go test ./...`, `go vet ./...` and `go test -race -shuffle=on ./...` on a runner with a C compiler for the race detector. The CI workflow contains the bounded fuzz targets.
- Run `TFCK_PROPERTY_CASES=5000 go test ./internal/analysis -run '^TestSymbolicProperties$' -count=1 -v` for 20,000 generated modules across four logged seeds. Set `TFCK_TERRAFORM` to a Terraform 1.15 or newer executable to enable the provider-free `TestSymbolicTerraformValidate` comparison.
- Run `bash internal/provider/prove.sh` and `bash internal/provider/mutate.sh`. The scripts count proved contracts and killed mutations. Proofs trust extraction, Gobra and its integer and slice models; they do not verify the callers' construction of those inputs.
- Run `python3 scripts/lsp_queue.py` and `python3 scripts/nullability.py`. Install the target Terraform version for the differential. The optional `python3 scripts/schema.py ./tfck` uses Python jsonschema 4.18 or newer and referencing.
- Run `bash scripts/performance.sh` on Linux for the latency and memory budgets. See [performance](architecture.md#performance) for measurements of real modules and for profiling.

| Evidence | Coverage and boundaries |
| --- | --- |
| [Gobra proofs](../internal/provider/README.md#proof-reproducibility) | Default and constraint decisions, length bounds, expansion and budget decisions, the spread of a change to calling modules, diagnostic certainty and exit precedence, provider package and RPC policies, edit conflicts and preserved byte gaps, editor byte ranges and UTF-16 column steps. |
| Generated properties | Findings for one input value hold for random other inputs, a variable file gives the same errors as a concrete run, and override files equal a module merged by hand. A definite finding is checked at the same site with partial and complete sampled inputs; symbolic and concrete runs are compared with cached runs. Generated cases check redaction in diagnostic and trace formats and editor diagnostics, and compare whole-file splices with right-to-left edits. |
| Example tests and external checks | HCL parsing, refinement and instance selection, input precedence, cty conversions, root and symlink handling, token targeting and edit rebasing, editor rename and transport, provider path selection and live RPC. Unicode round trips are also fuzzed. These checks do not prove all paths or inputs. |

### Unchecked findings on real modules

Deferred findings in symbolic mode on three pinned public modules, compatible profile. See [trials](trials.md) for the method and a wider corpus.

| | Before | Now |
| --- | ---: | ---: |
| Without a provider | 211 | 100 |
| With the stable providers | 118 | 4 |

Without providers, 97 of the 100 deferred findings are missing schemas. With stable providers, three input-dependent conditions and one Google beta schema remain deferred.

### Hosted evidence

For each new commit run the [hosted evidence check](release.md) against that exact revision. Pending, skipped, cancelled, incomplete and stale evidence must not authorize a release. Performance budgets are enforced in the Linux compatibility job: 3 s for a cold run, 100 ms from an edit to hover and to full static diagnostics, and 512 MiB of memory on 10,000 declarations.

## History

Work after the first seven stages has been driven by three measures: how much of a real module stays unchecked, an [acceptance table](../cmd/tfck/acceptance_test.go) with one row per promise, and false alarms found on public code. Older plans and measurements are in the Git history of this file.
