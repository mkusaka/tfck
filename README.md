# tfck

Inspect Terraform before planning. tfck reads configuration and optional input files. Normal analysis needs no state, backend, cloud credentials, network, Terraform executable or installed providers.

**Status**: pre-release; flags and diagnostic codes can still change. The compatibility target is Terraform 1.15.0. Use this alongside Terraform validation and planning. A clean report only covers checks tfck could perform.

## Start

There is no release yet; [build from source](#build) and put `tfck` on your PATH. In a Terraform root:

```sh
tfck init .       # once per provider or module version; needs terraform on PATH
tfck diagnose .   # static, starts no provider
tfck diagnose . --provider-validation rpc   # also asks the installed providers
```

### Build

Install the Go version recorded in go.mod. From the repository root:

```sh
go build -trimpath -o tfck ./cmd/tfck
./tfck diagnose examples/queues --offline --format json \
  --schema internal/provider/testdata/aws-schema.json \
  --catalog internal/provider/testdata/aws-catalog.json
./tfck debug examples/queues --var-file sample.inputs
./tfck type local.queues --root examples/queues
./tfck explain 'local.queues["worker"].seconds' --root examples/queues --var-file sample.inputs
```

The queue example deliberately allows integer delays up to 1200 while the illustrative catalog caps them at 900. With no inputs the range mismatch is possible. A live provider can also reject the 1200 endpoint without the catalog. Add `--var-file sample.inputs` to the first command to see the failing input and related expressions. Fixtures are synthetic. They are not an authoritative AWS ruleset.

## Commands

<!-- desc: Commands, analysis modes, report formats and exit status codes. -->

| Command | Purpose |
| --- | --- |
| `diagnose DIR`, `check DIR` | Text, JSON, SARIF or GitHub annotation diagnostics |
| `fix DIR` | Preview verified repairs as a unified diff or JSON; apply with `--write` |
| `debug DIR` | JSON declaration graph, loop bindings, assignment types, source ranges, dependencies and diagnostics |
| `type EXPR`, `explain EXPR` | Evaluate an expression against a module snapshot, optionally include its graph |
| `init [DIR]` | Install modules and providers without reading state, then cache provider schemas |
| `schema [DIR]` | Run verified, installed providers to fill the local schema cache without diagnosing |
| `catalog MANIFEST...` | Merge reviewed provider manifests, including version and digest |
| `constraints RESOURCE.ATTRIBUTE --catalog FILE` | Inspect a rule set |
| `affected [DIR] --base REV` | List the root modules that changes can affect |
| `repository [DIR]` | Check root modules against each other: shared state and remote state outputs |
| `query -p PATTERN [DIR]` | Find and rewrite code with [ast-grep patterns](docs/query.md), or find declarations with selectors; `--info` shows docs, types and references |
| `rename`, `delete`, `move OLD NEW` | Change declarations and paths together with everything that refers to them; apply with `-U` |
| `docs [ID]`, `docs search QUERY` | Browse and search the documentation offline |
| `lsp` | Start the language server over standard input/output |

Symbolic mode is the default. It keeps variables unknown even with defaults, tries permitted values, omitted inputs and each `.tfvars` file in the root as separate [cases](docs/rules.md#cases), and ignores `TF_VAR_*`, so CI results do not depend on those environment variables. Concrete mode reads defaults, `TF_VAR_name`, `terraform.tfvars`, `terraform.tfvars.json`, auto variable files in filename order, then explicit variable files in argument order (later sources win). An explicit variable file selects concrete evaluation. Relative variable filenames resolve against the module. Schema and catalog paths resolve against the process working directory. Use `--profile strict` to make duplicate and extra object keys errors and to warn about implicit primitive conversions. See [input rules](docs/rules.md#input-recovery-and-provider-selection) for parsing and privacy.

The [JSON contract](docs/diagnostics.schema.json) uses slash-separated filenames relative to the analysis root, 1-based Unicode code point columns and exclusive ends. Local module paths can start with `../`, such as `../../modules/worker/main.tf`. Diagnostics have stable IDs for identical inputs. Exit status 2 means invocation or processing failure, 1 means errors, 3 means unresolved checks with `--require-complete`, and 0 means no blocking diagnostics. Use `--fail-on warning` to block on review findings as well. Inspect deferred counts even on success. Findings can include the offending value, the expected contract, a suggested replacement and the provider message. SARIF puts these details in result properties. Values marked sensitive or ephemeral are omitted. RPC findings also omit both the value and provider message if any configuration value is marked or a non-null schema-sensitive or write-only input is supplied. Source snippets are omitted; relative filenames, declaration identifiers and valid identifiers in unmarked object types can be visible. Treat reports as project data.

`tfck init` lets Terraform download modules and providers into `.terraform/tfck`, apart from your own `.terraform`. It never contacts the backend and reads no state, not even a local `terraform.tfstate`, which `terraform init -backend=false` does read. Private registries and Git hosts use your usual Terraform credentials. Like `terraform init`, it creates or updates `.terraform.lock.hcl`. It then caches schemas as `tfck schema` does. With `--provider-source` it also downloads the providers' source from GitHub, tens of megabytes per provider and version, so that `diagnose --base` can [warn about changes that replace a resource](docs/rules.md#comparison-with-a-base-revision). Add `--base REV` to also read the versions locked at that revision and find defaults that change with a provider upgrade.

Run `tfck schema DIR` on a trusted root that `terraform init` has prepared to only fill the schema cache. Both commands execute installed providers after verifying them against the lockfile. Discovered providers also fill the cache during opt-in RPC diagnosis and editor validation. Static CLI and editor passes use the cache without starting providers or using the network, including with `--offline`. They require the exact source, version and a matching locked `h1:` hash. Set `TFCK_CACHE_DIR` to override the default system user cache directory plus `tfck/schemas`. There is no automatic eviction.

An explicit `--schema FILE` snapshot from `terraform providers schema -json` takes precedence over matching cached resource types. `terraform_data` and `data.terraform_remote_state` have built-in schemas; tfck does not read remote state.

`tfck diagnose DIR --provider-validation rpc` runs locally installed providers whose packages match an `h1:` hash in the root lockfile. It reports unavailable providers on stderr and continues with the others. Repeat `--provider-bin [ADDRESS=]FILE` to select trusted executables explicitly instead of discovery. Use an address such as `hashicorp/google-beta` to pin the binary to that source. Without an address, tfck tries to match the executable name to a declared provider, then falls back to an unambiguous resource type match. Schemas are selected through each module's `required_providers` and provider aliases and remaps; a missing schema defers validation rather than using another addressed provider's schema. Both modes run third-party code with process permissions; use them only in trusted environments. `--offline` forbids RPC, and tfck never installs providers. The language server is also static by default; `tfck lsp --provider-validation rpc` adds [background validation](internal/lsp/README.md#optional-provider-validation) for trusted workspaces. See [provider limits](internal/provider/README.md).

## Offline documentation

The binary contains the documentation of its version. `tfck docs` lists the sections, `tfck docs rules/cases` prints one with its subsections, and `tfck docs --all` prints everything. `tfck docs search "ignore a finding"` ranks up to five sections as JSON; it accepts English queries and diagnostic codes such as `TFCK_MOVED`.

## Pull requests

`tfck affected DIR --base REV` lists the root modules below a directory that the changes since a revision can affect: their own files, the local modules they call, directly or not, and files next to or named in that configuration. A root module is a directory that no other directory calls. `tfck diagnose ROOT --base REV` also reports [renames without `moved` blocks and changes that break callers](docs/rules.md#comparison-with-a-base-revision). The action checks the affected roots this way, runs `tfck repository`, and annotates the pull request:

```yaml
on: pull_request
permissions:
  contents: read
jobs:
  tfck:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
        with:
          fetch-depth: 0 # to compare with the base
      - uses: hashicorp/setup-terraform@v4
      - uses: mkusaka/tfck@main # pin a commit
        with:
          directory: envs
```

It needs no cloud credentials. `tfck init` runs the providers that the pull request selects, so do not use it with `pull_request_target` or with secrets in the job. Set `init: "false"` to run only the checks that need neither modules nor providers. For other systems, run `affected`, `init` and `diagnose --format sarif` yourself.

## Automatic fixes

Run `tfck fix DIR` to preview safe repairs without changing any files. Add `--write` to apply the verified edits to regular `.tf` files within the analysis root. For a skipped edit outside the root, `fix` names the module directory to use as the root instead. Add `--unsafe` to include [opt-in rewrites](docs/rules.md#automatic-fixes). `fix` uses the same analysis options as `diagnose`, including `--suppress`. It exits 1 if a preview contains edits, 0 if there are no edits or all edits were written, and 2 if the command fails. This status is about edits, not whether the configuration is clean. Use `diagnose` with `--fail-on` or `--require-complete` to enforce a diagnostic exit policy.

Use `--format json` for an array of edits with relative `file`, `range` (1-based Unicode code points, exclusive end), `replacement`, `diagnostic_id`, `code`, and `safety`. The ranges refer to the original files; apply the edits together. A repair can require multiple edits. With `--write`, text output is silent on success and JSON lists the edits that were written. Skipped conflicting or unverified edits are reported on stderr.

**Treat fix output as source code.** Unlike diagnostic reports, a diff includes unchanged context and changed source lines, which can contain secrets written in configuration. JSON contains replacement text, not evaluated input values.

## Engineering

- [Plan](docs/plan.md) and [architecture](docs/architecture.md)
- [Function semantics](internal/builtin/README.md) and [editor behavior](internal/lsp/README.md)
- [Release process](docs/release.md)

Run `go test ./...` for the offline suite. CI also runs race checks, fuzzing, provider validation, Gobra, mutation tests, differential checks and performance budgets. Report issues with an anonymized minimal fixture, version and expected diagnostic. Never upload state, real variable files or credentials.

To turn a rule off or change it to a warning or an error, add a [`.tfck.hcl`](docs/rules.md#rule-levels). For a finding on a single line, add `# tfck:ignore CODE reason` on that line or immediately before it. Use `--suppress FILE` for reviewed exceptions pinned to exact diagnostic IDs, with a JSON object mapping IDs to nonempty justification strings. Neither form suppresses syntax errors or deferred checks. The JSON report lists applied IDs without the reasons. See [inline suppressions](docs/rules.md#inline-suppressions) for scope and stale-comment warnings.

[Trials on public modules](docs/trials.md) describe the survey for false alarms and what remains unchecked.

## Nullability and fallbacks

Check the [diagnostic rules](docs/rules.md) and [input contracts](docs/nullability.md). For example, run `./tfck debug examples/nulls` and inspect `nodes[].nullability`. A nullable value can be safe to read. In that case `try` returns null and does not select a replacement. A nullable parent can make attribute access fail. tfck distinguishes these cases.
