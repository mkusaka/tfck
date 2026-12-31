# Changelog

## 0.1.0

Not released yet. The compatibility target is Terraform 1.15.0.

- Analyze modules installed by `terraform init` and local modules outside the root, such as `../../modules/name`.
- Report language-level errors: sensitive or ephemeral values in outputs and arguments, unsupported or missing arguments in language blocks, unknown `ignore_changes` paths and references where a constant is required.
- Report conflicts that otherwise appear first in `terraform plan`: a `moved` or `removed` object that is still declared, and an `import` target that is not.
- Validate provider blocks, provider functions, data sources in checks, provisioners, connections and provider action configurations. Check lifecycle action references.
- Apply Terraform override files before diagnostics and fixes. Accept escaping blocks and newer syntax such as `lifecycle.destroy`, const provider requirements and `state_store` without treating the 1.15 compatibility target as a syntax ceiling.
- Cache provider schemas with `tfck schema DIR` or during provider validation. Later static runs use them without starting a provider.
- Warn about comparisons that cannot be true, such as `var.names == []`, map lookups that miss a permitted value, unguarded reads of optional objects, and defaults that fail their own validation.
- Install modules and providers with `tfck init`, which reads no state.
- Report provider aliases that are not configured, or not passed to a module that requires them.
- Report provider version constraints that conflict between modules or with the lockfile.
- List the root modules that a change affects with `tfck affected`, and check them in a pull request with the GitHub action.
- Analyze boolean inputs, permitted strings and every variable file in the root as separate cases, such as `when var.create is false` or `when using prod.tfvars`.
- Accept the long form `resource.TYPE.NAME`, and evaluate `lookup` on objects as Terraform does: a default can have any type, and only the selected value passes on its sensitive mark.
- Diagnose large modules three to five times faster by sharing syntax between cases and skipping declarations that a case cannot affect.
- Check `terraform test` files: references, variable types, run order and assertions that fail for the values in the file.
- Compare with a base revision (`diagnose --base REV`): renames and new instance keys without `moved` blocks, and changes that break callers of a module.
- Check roots against each other: shared state and missing remote state outputs. Warn about lockfiles for a single platform.
- Show cases in the editor and complete the arguments of resources, nested blocks and module calls. Rewrite `var.names == []` to a length test with `--fix --unsafe`.
- Report invalid module source addresses, unknown backends, experiments, duplicate provider blocks, and references to `each`, `count`, `self`, `path` or `terraform` that `try` would hide. List unused declarations when `TFCK_UNUSED` is enabled.
- Check the body of a resource, data source or action without instances, and the instance keys in `action_trigger`.
- Report resource types that the provider does not have, and values outside the ranges and lists in its schema descriptions.
- Report duplicate import blocks and one ID imported into two resources. Warn about misspelled types in `moved` and `removed` blocks, which Terraform ignores.
- Warn about variables without a type, quoted numbers and booleans, numbers such as `1.10` that lose digits as strings, and inputs whose default cannot work.
- List unpinned modules and providers, and legacy syntax when `TFCK_UNPINNED` or `TFCK_LEGACY` is enabled.
- Read and search the documentation offline with `tfck docs` and `tfck docs search`.
- Follow values through conditionals, maps, locals, input defaults and module arguments, and warn when one that can arrive is outside the provider's limits (`TFCK_VALUE`).
- Warn when a null written by a caller, or an omitted optional attribute, reaches an operation that fails on null.
- With `--base`, warn about changed arguments that force a replacement (`TFCK_REPLACE`). `tfck init --provider-source` learns them from the providers' source.
- Accept syntax of Terraform 1.16 and 1.17: the `store` block of `terraform_data`, `on_failure` in `action_trigger`, and locals in `required_providers`. Warn about import blocks in modules whose target does not exist.
- Compare replacements for each variable file, and say when `prevent_destroy` makes the plan fail.
- Read attributes of blocks that can appear only once, such as `timeouts`, without a false error.
- With `--base`, warn when a provider upgrade changes the default of an argument that a resource leaves out (`TFCK_PROVIDER_DEFAULT`).
- One command to check, find and change code: `tfck [PLACE...] [-p PATTERN | -k SELECTOR]`. Places are directories, files, patterns such as `modules/**`, or a position. Patterns have the syntax of ast-grep. `--level info` adds docs, types and references of the symbols.
- Change the selected code with `--fix`, `--rewrite`, `--rename`, `--delete` and `--move`, in all modules at once. `--dry-run` shows the changes instead.
- Check a module together with the roots that call it.
- Find failures that an unknown input hides from `terraform validate`: `format` with too few values, invalid patterns in `replace`, validations that are no bool, optional attributes used where null fails, and settings that only some environments have.
- Find unused inputs, outputs and modules across a repository (`TFCK_UNUSED`), also inputs that are only passed on to modules that do not use them.
- In the editor, follow and rename module arguments and outputs across modules, update sources when files move, add `moved` blocks to renames, and offer formatting, workspace symbols, highlights, links and signature help.
- Set a rule to `off`, `warn` or `error` in `.tfck.hcl`.
- Silence a finding on one line with `# tfck:ignore CODE reason`. Stale comments are reported.
- Read `TF_VAR_` inputs in concrete mode without ever displaying their values.
- An explicit null for an optional computed argument is unknown until apply, not null.
- Report as deferred only what was not checked. Unknown counts, keys and dynamic blocks are analyzed through a typed representative, and an error in it is an error with possible certainty.
- Discover installed providers with `--provider-validation rpc`, verify them against the lockfile, run several at once and select them by source address. The language server supports the same option.
- Warn when a variable validation permits a value that the live provider rejects, without a catalog.
- Show expected and actual values, suggestions and the provider's explanation in findings. Sensitive, ephemeral and write-only values stay hidden, together with any provider text that could quote them.
- Find misspelled attributes hidden by `try`, `can` and `lookup`, implicit conversions, and instance keys that are only known after apply.
- Analyze Terraform modules and provider constraints before planning. Diagnose unknown, nullable and sensitive inputs, projected loop values, validations and redundant fallbacks.
- Inspect symbolic and concrete results through text, versioned JSON, SARIF and a debug trace. Use strict mode to review potential issues separately.
- Check provider lockfile drift before applying versioned catalogs. Enable plugin execution explicitly for trusted providers.
- Provider findings name argument paths and point to nested arguments or block headers. Offline checks no longer reject possibly null assignments to computed-only arguments. Updated messages and ranges can change diagnostic IDs.
- Serve diagnostics, hover, completion, references, definitions and rename over stdio. Overlay open configuration and input files in both HCL and JSON.
- Apply verified Terraform repairs with `--fix`. Preview as a source diff or JSON with `--dry-run`, and opt in to value-preserving rewrites with `--unsafe`.
- Build candidate archives with dependency notices and checksums. See [release verification](docs/release.md) for tested platforms and open gates.
