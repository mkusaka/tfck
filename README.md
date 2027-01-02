# tfck

Inspect Terraform before planning. tfck reads configuration and optional input files. Normal analysis needs no state, backend, cloud credentials, network, Terraform executable or installed providers.

**Status**: pre-release; flags and diagnostic codes can still change. It follows Terraform 1.17, and 1.15 is the oldest version that it is tested against. Use this alongside Terraform validation and planning. A clean report only covers checks tfck could perform.

## Start

There is no release yet; [build from source](#build) and put `tfck` on your PATH. In a Terraform root:

```sh
tfck init .       # once per provider or module version; needs git for modules
tfck              # static, starts no provider
tfck init . --keep-providers && tfck --provider-validation rpc   # also asks the providers
```

### Build

Install the Go version recorded in go.mod. From the repository root:

```sh
go build -trimpath -o tfck ./cmd/tfck
./tfck examples/queues --offline --format json \
  --schema internal/provider/testdata/aws-schema.json \
  --catalog internal/provider/testdata/aws-catalog.json
./tfck debug examples/queues --var-file sample.inputs
./tfck type local.queues --root examples/queues
./tfck explain 'local.queues["worker"].seconds' --root examples/queues --var-file sample.inputs
```

The queue example deliberately allows integer delays up to 1200 while the illustrative catalog caps them at 900. With no inputs the range mismatch is possible. A live provider can also reject the 1200 endpoint without the catalog. Add `--var-file sample.inputs` to the first command to see the failing input and related expressions. Fixtures are synthetic. They are not an authoritative AWS ruleset.

## Commands

<!-- desc: Commands, analysis modes, report formats and exit status codes. -->

```sh
tfck                                      # check everything below the current directory
tfck 'modules/**' main.tf                 # directories, files or patterns
tfck modules/app/main.tf:12:9             # the declaration of the name there: docs, type, references and findings
tfck -p 'instance_type = $TYPE'           # code that matches an ast-grep pattern
tfck -k 'variable#region' --level error   # a selector, and only errors about it
tfck --level info                         # also unused code and all symbols
tfck --fix                                # change files; --dry-run shows the changes
tfck -k 'variable#region' --rename aws_region
```

The arguments say where to look, `-p` and `-k` what to look for, and an option such as `--fix`, `--rewrite`, `--rename`, `--delete` or `--move` what to change. See [finding and changing code](docs/query.md). The root modules that call a named module are analyzed as well, so that values from callers are checked. Of those roots only the findings inside the named places are shown.

| Other commands | Purpose |
| --- | --- |
| `init [DIR]` | Install modules and providers without reading state, then cache provider schemas |
| `schema [DIR]` | Run verified, installed providers to fill the local schema cache only |
| `affected [DIR] --base REV` | List the root modules that changes can affect |
| `debug DIR` | JSON declaration graph, loop bindings, assignment types, source ranges, dependencies and diagnostics |
| `type EXPR`, `explain EXPR` | Evaluate an expression against a module snapshot, optionally include its graph |
| `catalog MANIFEST...` | Merge reviewed provider manifests, including version and digest |
| `constraints RESOURCE.ATTRIBUTE --catalog FILE` | Inspect a rule set |
| `docs [ID]`, `docs CODE`, `docs search QUERY` | Browse and search the documentation offline, or explain a diagnostic code |
| `skill` | Print the [skill](skills/tfck/SKILL.md) for coding agents |
| `lsp` | Start the language server over standard input/output |

Symbolic mode is the default. It keeps variables unknown even with defaults, tries permitted values, omitted inputs and each `.tfvars` file in the root as separate [cases](docs/rules.md#cases), and ignores `TF_VAR_*`, so CI results do not depend on those environment variables. Concrete mode reads defaults, `TF_VAR_name`, `terraform.tfvars`, `terraform.tfvars.json`, auto variable files in filename order, then explicit variable files in argument order (later sources win). An explicit variable file selects concrete evaluation. `--var-file` needs the directory of one root module as the place, and relative names resolve against it. Schema and catalog paths resolve against the process working directory. Use `--profile strict` to make duplicate and extra object keys errors and to warn about implicit primitive conversions. See [input rules](docs/rules.md#input-recovery-and-provider-selection) for parsing and privacy.

The [JSON contract](docs/diagnostics.schema.json) uses slash-separated filenames relative to the current directory, or absolute ones if they are shorter, 1-based Unicode code point columns and exclusive ends. Diagnostics have stable IDs for identical inputs. Exit status 2 means that the command failed or nothing matched, 1 means errors, 3 means unresolved checks with `--require-complete`, and 0 means no blocking diagnostics. Use `--fail-on warn` to block on review findings as well. Inspect deferred counts even on success. Findings can include the offending value, the expected contract, a suggested replacement and the provider message. SARIF puts these details in result properties. Values marked sensitive or ephemeral are omitted. RPC findings also omit both the value and provider message if any configuration value is marked or a non-null schema-sensitive or write-only input is supplied. Source snippets are omitted; relative filenames, declaration identifiers and valid identifiers in unmarked object types can be visible. Treat reports as project data.

`tfck init` downloads modules from registries and Git into `.terraform/tfck`, apart from your own `.terraform`, and reads the schema of each provider once, without the `terraform` command. It never contacts the backend and reads no state. Like `terraform init`, it creates or updates `.terraform.lock.hcl`, selects the same versions, and uses only provider packages with a locked hash. For a new provider it compares the package with the checksum in the registry, but does not check the publisher's signature as Terraform does. Git uses your usual credentials. For what it cannot install itself, such as modules in private registries or buckets, it runs `terraform init` with your Terraform credentials if that command is on PATH. Executables of providers are kept only with `--keep-providers`, which `--provider-validation rpc` needs. With `--provider-source` it also downloads the providers' source from GitHub, tens of megabytes per provider and version, so that `tfck ROOT --base REV` can [warn about changes that replace a resource](docs/rules.md#comparison-with-a-base-revision). Add `--base REV` to also read the versions locked at that revision and find defaults that change with a provider upgrade.

Run `tfck schema DIR` on a trusted root that `terraform init` has prepared to only fill the schema cache. Both commands execute installed providers after verifying them against the lockfile. Discovered providers also fill the cache during opt-in RPC diagnosis and editor validation. Static CLI and editor passes use the cache without starting providers or using the network, including with `--offline`. They require the exact source, version and a matching locked `h1:` hash. For a provider that no lockfile entry selects, as in a module of its own or before the first `init`, tfck uses the newest cached version that the constraints of all modules permit. Errors that rest on such a schema become warnings that name the version. Set `TFCK_CACHE_DIR` to override the default system user cache directory plus `tfck/schemas`. There is no automatic eviction.

An explicit `--schema FILE` snapshot from `terraform providers schema -json` takes precedence over matching cached resource types. `terraform_data` and `data.terraform_remote_state` have built-in schemas; tfck does not read remote state.

`tfck DIR --provider-validation rpc` runs locally installed providers whose packages match an `h1:` hash in the root lockfile. It reports unavailable providers on stderr and continues with the others. Repeat `--provider-bin [ADDRESS=]FILE` to select trusted executables explicitly instead of discovery. Use an address such as `hashicorp/google-beta` to pin the binary to that source. Without an address, tfck tries to match the executable name to a declared provider, then falls back to an unambiguous resource type match. Schemas are selected through each module's `required_providers` and provider aliases and remaps; a missing schema defers validation rather than using another addressed provider's schema. Both modes run third-party code with process permissions; use them only in trusted environments. `--offline` forbids RPC, and tfck never installs providers. The language server is also static by default; `tfck lsp --provider-validation rpc` adds [background validation](internal/lsp/README.md#optional-provider-validation) for trusted workspaces. See [provider limits](internal/provider/README.md).

## Coding agents

An agent can use the command without configuration. [The skill](skills/tfck/SKILL.md) tells it when and how:

```sh
npx skills add mkusaka/tfck                                                # from this repository
mkdir -p .claude/skills/tfck && tfck skill > .claude/skills/tfck/SKILL.md  # the version of the binary
```

- `tfck docs TFCK_VALUE` explains a finding, and `tfck docs search` finds the rest offline.
- `tfck --format json` adds `fix` to a finding that tfck can repair, with exact ranges and replacements that a second analysis has verified, or `fix_skipped` with the reason why a repair was refused.
- Places, patterns and actions print the same JSON as ast-grep, and every action has `--dry-run`.
- Errors about a wrong option or command name the likely one.

## Repeated runs

tfck remembers the result for each root module and checks a root again only if something it depends on has changed, such as a file, a called module, a provider schema or tfck itself. This needs no option. `--no-cache` checks everything again, and `tfck cache clean` removes all results.

## Offline documentation

The binary contains the documentation of its version. `tfck docs` lists the sections, `tfck docs rules/cases` prints one with its subsections, and `tfck docs --all` prints everything. `tfck docs search "ignore a finding"` ranks up to five sections as JSON; it accepts English queries and diagnostic codes such as `TFCK_MOVED`.

## Pull requests

`tfck affected DIR --base REV` lists the root modules below a directory that the changes since a revision can affect: their own files, the local modules they call, directly or not, and files next to or named in that configuration. A root module is a directory that no other directory calls. `tfck ROOT --base REV` also reports [renames without `moved` blocks and changes that break callers](docs/rules.md#comparison-with-a-base-revision). The action checks the affected roots this way, also [against each other](docs/rules.md#checks-between-roots), and annotates the pull request:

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

It needs no cloud credentials. `tfck init` runs the providers that the pull request selects, so do not use it with `pull_request_target` or with secrets in the job. Set `init: "false"` to run only the checks that need neither modules nor providers. For other systems, run `tfck affected`, `tfck init` and `tfck ROOT... --format sarif` yourself.

For repositories with many modules on a machine with enough memory, set `GOGC=200` or `GOGC=400`. tfck then collects garbage less often, which [saves processor time](docs/architecture.md#performance).

## Automatic fixes

`tfck --fix` applies verified repairs to regular `.tf` files in the selected places, lists them, and then reports what is left, so the exit status describes the configuration afterwards. `tfck --fix --dry-run` prints a unified diff instead and changes nothing. It exits 1 if there are edits. For a skipped edit in a module outside the places, tfck names the directory to add. Add `--unsafe` to include [opt-in rewrites](docs/rules.md#automatic-fixes). With `-p`, `-k` or a position, only findings about that code are repaired.

With `--dry-run --format json` the output is an array of edits with relative `file`, `range` (1-based Unicode code points, exclusive end), `replacement`, `diagnostic_id`, `code`, and `safety`. The ranges refer to the original files; apply the edits together. A repair can require multiple edits. Without `--dry-run`, the JSON report has the same list in `fixed`. Skipped conflicting or unverified edits are reported on stderr.

**Treat fix output as source code.** Unlike diagnostic reports, a diff includes unchanged context and changed source lines, which can contain secrets written in configuration. JSON contains replacement text, not evaluated input values.

## Engineering

- [Plan](docs/plan.md) and [architecture](docs/architecture.md)
- [Function semantics](internal/builtin/README.md) and [editor behavior](internal/lsp/README.md)
- [Release process](docs/release.md)

Run `go test ./...` for the offline suite. CI also runs race checks, fuzzing, provider validation, [Gobra proofs](internal/provider/README.md#proof-reproducibility), mutation tests, [crosschecks](docs/plan.md#verification) against Terraform and performance budgets. Report issues with an anonymized minimal fixture, version and expected diagnostic. Never upload state, real variable files or credentials.

To turn a rule off or change it to a warning or an error, add a [`.tfck.hcl`](docs/rules.md#rule-levels). For a finding on a single line, add `# tfck:ignore CODE reason` on that line or immediately before it. Use `--suppress FILE` for reviewed exceptions pinned to exact diagnostic IDs, with a JSON object mapping IDs to nonempty justification strings. Neither form suppresses syntax errors or deferred checks. The JSON report lists applied IDs without the reasons. See [inline suppressions](docs/rules.md#inline-suppressions) for scope and stale-comment warnings.

[Trials on public modules](docs/trials.md) describe the survey for false alarms and what remains unchecked.

## Nullability and fallbacks

Check the [diagnostic rules](docs/rules.md) and [input contracts](docs/nullability.md). For example, run `./tfck debug examples/nulls` and inspect `nodes[].nullability`. A nullable value can be safe to read. In that case `try` returns null and does not select a replacement. A nullable parent can make attribute access fail. tfck distinguishes these cases.
