# Architecture

## Packages

Each package only imports those below it. `internal/analysis` knows nothing about the command line, the editor or edits.

| Package | Purpose |
| --- | --- |
| `cmd/tfck` | Options (`options.go`), places (`places.go`), checks and actions (`check.go`), formats (`output.go`) and one file for each group of other commands |
| `internal/lsp` | The index of declarations and references in a workspace. Search, rename, move and delete on the command line use it, and the editor session (`server.go`) as well |
| `internal/fix` | Turns findings into edits and verifies them with a second analysis |
| `internal/analysis` | Reads modules, evaluates them and reports findings |
| `internal/provider` | Schemas, limits, the schema cache, and validation by a live provider |
| `internal/provider/source` | Learns limits, replacements and defaults from the Go source of a provider |
| `internal/builtin` | The functions of Terraform |
| `internal/rule` | The list of diagnostic codes. Suppressions, levels, repairs and documentation use it |
| `internal/pattern`, `internal/selector`, `internal/query`, `internal/graph`, `internal/marks`, `internal/docsearch` | Small parts without knowledge of each other |
| `internal/crosscheck`, `internal/mutate`, `internal/testutil` | Tests across all packages, and tools for tests |

In `internal/analysis`, `module.go` reads and binds declarations, `instances.go` expands and checks them, `eval.go` evaluates expressions, and `cases.go` repeats this for permitted inputs. `reach.go`, `expansion_refs.go` and `facts.go` prove what holds for unknown values. The other files contain one topic each, named after it. The package is large because these checks share the evaluation state of a module. `internal/lsp` holds both the index and the protocol for a similar reason: a split would have exported about 110 names and separated nothing.

Files that end in `_policy.go` contain small functions without dependencies whose contracts are [proven](../internal/provider/README.md#proof-reproducibility).

## Scope and decisions

One module snapshot serves both the CLI and the stdio server. The main design constraint is preserving evidence when evaluation cannot produce a value. The offline analyzer never reads state as an input to inference. A configuration may explicitly read a file through a built-in, subject to the evaluator's file policy.

1. HCL v2 parses native and JSON files. A session owns locations, deduplication and expansion budgets. Local child modules can be resolved through `./` or `../`, including outside the selected root. Already installed modules are resolved through the root's manifest. Symlinked child directories are not followed.
2. A module binds declarations before demand-driven evaluation. Call expansion, instance inputs and instance outputs are evaluated separately. Active and completed declarations distinguish cycles from shared dependencies. Each instance has its own input environment. A final walk checks declarations not needed by any output. References create edges in a debug snapshot; an edge to a call can represent a single output dependency.
3. cty supplies conversion and partial values. A typed unknown, an unknown type, null and an empty collection have different behavior. For an unknown expansion, evaluate a representative instance. A known empty input produces no instance diagnostics. For a known object, bind entries separately to preserve heterogeneous shapes. Defer checks that could not be performed, not every unknown expansion. For example, an unknown condition still defers its check, but an input-only map with a valid `for_each` type does not defer the key check.
4. Source tracing follows direct inputs and key-preserving projections. Fall back to the assignment when correlation cannot be established. Avoid printing dynamic keys or original values. The registry applies provider-specific marks before rendering trace attributes.
5. Schema decoding, reviewed rules and raw validation RPCs are separate. Offline operation remains possible when no executable can start. The protocol fixture uses a separate process, because client and server register the same protobuf descriptors.
6. The editor maintains immutable query inputs and a bounded parsed-file cache. One run of the command reads each file once (`analysis.Disk`), and its roots share the files and decoded schemas. Cases of one root also share syntax trees. Names and content digests control syntax reuse. Recompute semantic results when inputs change. Stale work is canceled before diagnostics are published.
7. Provider schemas and connections are keyed by source address and resource type, resolved through each module's `required_providers`, aliases and remaps. Provider configurations share resource normalization, diagnostic locations and redaction. Function signatures supply types without executing the function. Discovery runs a package only if its hash is in the lockfile and atomically caches its schemas by source, version, `h1:` package hash and cache format. Static CLI and editor passes reopen the root lockfile and decode only requested entries; explicit snapshots take precedence. A cache miss does not start a provider. Editor sessions keep opt-in providers alive per root and publish static results first. Hover and most completion use the separate syntax index. Argument names come from the schema cache and the inputs of the called module.
8. Automatic fixes are edits derived from findings, applied to an in-memory overlay and analyzed again. The analyzer itself never writes files. The command line and the editor share one locator for the token to replace.
9. Decisions that must not be wrong, such as redaction, package verification and the meaning of silence about an expansion, are small pure functions with [proven contracts](../internal/provider/README.md#proof-reproducibility).

## Output

Only debug and expression queries collect the full declaration graph. The output protocol is intentionally smaller than the internal representation. It exposes types and knownness without serializing cty values. Diagnostics can include bounded display text for individual unmarked values. Debug output is for developers and may evolve. The diagnostic JSON contract has a versioned schema. SARIF uses Unicode code points. LSP uses UTF-16.

## Remaining precision limits

- Partial evaluation cannot decide conditions requiring unknown inputs unless it can prove the result across the full domain, such as a validation over one boolean input. Dynamic block cardinality uses intervals for successful non-null collections. The bounds walk handles fixed-shape branches, cty lengths, selected projections and collection functions; it does not prove arbitrary correlations, filter matches or set-element distinctness. A separate reference walk follows expansion shape through locals and module arguments and outputs. Data sources, complex transformations and unsupported projections can leave expansion checks deferred even when the result type is known.
- Schema-only checks cannot enumerate all provider validators. Generic catalogs require reviewed rules. A conflicting provider lock or unreadable lockfile disables the affected versioned rules. The analyzer never downloads a replacement catalog. Opt-in RPC can use several explicit executables or discover locally installed packages verified against the root lockfile.
- State-dependent computed values, live lookups, module downloads and apply-time checks are outside the static contract. Migration checks compare addresses with declared objects and known instances; move dependency comparisons are budgeted. Resource and import expansion are also budgeted. HCL expression evaluation itself is not a resource sandbox.
- JSON becomes native syntax when it is read, so that each check exists once: expressions in any file, and nested blocks of a provider by its schema. Patterns, automatic fixes and inline suppressions work on native files only.
- The editor's fast index and diagnostic analyzer have different precision. The index is module-local. Full diagnostics and hover latency must be reported separately.
- The bounded syntax cache holds parsed source in process memory. Only [results of earlier runs](#results-of-earlier-runs) are kept on the disk. There is no telemetry. Do not enable plugins on untrusted workspaces.

## Performance

Symbolic diagnosis analyzes each root module once in general and once per [case](rules.md#cases), in parallel. Four things keep this fast:

- Cases share source files, syntax trees and facts derived from syntax, and each case evaluates only the root declarations that depend on the assumed inputs. A property test compares this with evaluating everything.
- Roots share the files, decoded resource types and syntax trees of a run. A tree belongs to a name and a content, so the examples of a module share what they all call.
- Values of nested blocks are built in one pass and only where they are needed. Some provider types, such as web ACLs, have thousands of nested attributes, and comparing or copying such a type costs more than all checks. A property test compares the single pass with the general steps.
- The command sets a garbage collection target of 400 percent, which trades memory for time in a short process, and returns to 100 percent once 100 MiB are in use. Set `GOGC` to choose another value: for a module with 22 examples, `GOGC=200` saved 12 percent of the processor time and needed half as much memory again, and `GOGC=400` saved 20 percent and needed more than twice the memory.

Median wall time, processor time and memory for the JSON report of all modules in a repository, with cached schemas and provider sources, on an 18-core Apple silicon laptop:

| Repository | Wall | Processor | Memory |
| --- | --- | --- | --- |
| terraform-aws-vpc, with examples and submodules | 0.24 s | 1.4 s | 360 MB |
| terraform-aws-eks, with examples and submodules | 0.48 s | 2.0 s | 460 MB |
| terraform-google-kubernetes-engine, with examples and submodules | 1.1 s | 12 s | 580 MB |

The JSON report verifies repairs with a second analysis, which the text report leaves out.

### Results of earlier runs

The command keeps the report of each root, and the repairs for each module, in the `results` directory of the schema cache, and uses them again while nothing that they depend on has changed. Over 348 public modules, a second run takes a tenth of the time.

There is no graph of dependencies, which would have to predict what an analysis reads. Instead `analysis.Disk` records each look at the disk while the analysis runs: the content of files, the entries of directories, the targets of links, the installed modules, and the results of functions such as `fileset`, also when there was nothing. A later run looks at the same places and compares digests. If one differs, the whole root is analyzed again, because a module has no result of its own: it depends on the values that its callers pass. The tfck program, the rules, the lockfiles and the cached schemas are compared as well.

Results are not kept in concrete mode, with `--base`, `--schema`, `--catalog` or a running provider, nor while looking for unused code. They contain what the report shows, without sensitive values, and digests of files. Files are only readable by the user, and are removed after 30 days without use. `scripts/mistakes.sh` exercises the cache in CI: it edits the same modules hundreds of times and compares each report with Terraform.

Code in `internal/analysis` and `internal/builtin` must not read the disk in another way, which the linter checks.

To measure or profile the whole command, set `TFCK_BENCH_ROOTS` to a path list of real directories and `TFCK_BENCH_CACHE` to a schema cache. Without them the benchmark uses a generated module and no schemas.

```sh
go test ./cmd/tfck -run '^$' -bench BenchmarkDiagnose -benchmem -cpuprofile cpu.out -memprofile mem.out
go tool pprof -top -sample_index=alloc_space mem.out
```

Add `-cum -lines` and search the list for `tfck` to see which lines lead to slow library calls. A profile names functions of tfck, not the code that keeps them busy. `TFCK_SLOWEST=20 tfck DIR` lists the 20 declarations that took the most time on standard error, without the time of what they refer to, and how often each was evaluated. Many evaluations of one expensive declaration mean that its value could be shared. Times of parallel roots add up. The list ends with the resources that had no instance in any analysis.

## Verification boundaries

Gobra proves contracts of small functions, not the correctness of the parser, the inference or the whole program. Everything else rests on tests with finite samples. [Evidence](plan.md#evidence) lists what each kind of test covers.

## Agent inspection

Run `tfck debug DIR` for the internal trace. The result is a snapshot, not a persistent identity service. An address names a declaration, iteration binding or assignment. Repeated assignment and binding nodes share a one-based instance ordinal within that expansion. Virtual representatives are labeled. Iteration bindings do not serialize key values. Unmarked object types show valid attribute identifiers, including keys represented as object attributes. Module invocations can repeat addresses across separate expansions.

Input nodes record whether the source was symbolic, an assignment, an omitted default, a default selected by null, or a missing required value. Nullability and knownness are separate. A non-null string can still have an unknown value. A null string is known. Marked nodes omit their origin and redact the type. An expression query has its own node. Edges represent discovered dependencies. They do not establish path reachability.
