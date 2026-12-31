# Architecture

## Scope and decisions

The first slice connects a module snapshot to both the CLI and stdio server. The main design constraint is preserving evidence when evaluation cannot produce a value. The offline analyzer never reads state as an input to inference. A configuration may explicitly read a file through a built-in, subject to the evaluator's file policy.

1. HCL v2 parses native and JSON files. A session owns locations, deduplication and expansion budgets. Local child modules can be resolved through `./` or `../`, including outside the selected root. Already installed modules are resolved through the root's manifest. Symlinked child directories are not followed.
2. A module binds declarations before demand-driven evaluation. Call expansion, instance inputs and instance outputs are evaluated separately. Active and completed declarations distinguish cycles from shared dependencies. Each instance has its own input environment. A final walk checks declarations not needed by any output. References create edges in a debug snapshot; an edge to a call can represent a single output dependency.
3. cty supplies conversion and partial values. A typed unknown, an unknown type, null and an empty collection have different behavior. For an unknown expansion, evaluate a representative instance. A known empty input produces no instance diagnostics. For a known object, bind entries separately to preserve heterogeneous shapes. Defer checks that could not be performed, not every unknown expansion. For example, an unknown condition still defers its check, but an input-only map with a valid `for_each` type does not defer the key check.
4. Source tracing follows direct inputs and key-preserving projections. Fall back to the assignment when correlation cannot be established. Avoid printing dynamic keys or original values. The registry applies provider-specific marks before rendering trace attributes.
5. Schema decoding, reviewed rules and raw validation RPCs are separate. Offline operation remains possible when no executable can start. The protocol fixture uses a separate process to avoid registering duplicate protobuf descriptors. Compiling a server into the client test binary previously caused a package initialization panic.
6. The editor maintains immutable query inputs and a bounded parsed-file cache. The CLI pays no persistent cache cost. Names and content digests control syntax reuse. Recompute semantic results when inputs change. Stale work is canceled before diagnostics are published.
7. Provider schemas and connections are keyed by source address and resource type, resolved through each module's `required_providers`, aliases and remaps. Provider configurations share resource normalization, diagnostic locations and redaction. Function signatures supply types without executing the function. Discovery runs a package only if its hash is in the lockfile and atomically caches its schemas by source, version, `h1:` package hash and cache format. Static CLI and editor passes reopen the root lockfile and decode only requested entries; explicit snapshots take precedence. A cache miss does not start a provider. Editor sessions keep opt-in providers alive per root and publish static results first. Hover and completion use the separate syntax index, not provider schemas.
8. Automatic fixes are edits derived from findings, applied to an in-memory overlay and analyzed again. The analyzer itself never writes files. The command line and the editor share one locator for the token to replace.
9. Decisions that must not be wrong, such as redaction, package verification and the meaning of silence about an expansion, are small pure functions with [proven contracts](../internal/provider/README.md#proof-reproducibility).

## What changed after review

The first implementation collected the full declaration graph for every invocation. Only debug and expression queries now request it. Literal locals skip environment construction. The editor can reuse syntax across revisions and the provider validator avoids scanning optional absent fields. A full Salsa port would require additional invalidation proofs across schema, environment and module boundaries. The current design keeps a fresh semantic pass as the correctness reference.

The output protocol is intentionally smaller than the internal representation. It exposes types and knownness without serializing cty values. Diagnostics can include bounded display text for individual unmarked values. Debug output is for developers and may evolve. The diagnostic JSON contract has a versioned schema. SARIF uses Unicode code points. LSP uses UTF-16.

## Remaining precision limits

- Partial evaluation cannot decide conditions requiring unknown inputs unless it can prove the result across the full domain, such as a validation over one boolean input. Dynamic block cardinality uses intervals for successful non-null collections. The bounds walk handles fixed-shape branches, cty lengths, selected projections and collection functions; it does not prove arbitrary correlations, filter matches or set-element distinctness. A separate reference walk follows expansion shape through locals and module arguments and outputs. Data sources, complex transformations and unsupported projections can leave expansion checks deferred even when the result type is known.
- Schema-only checks cannot enumerate all provider validators. Generic catalogs require reviewed rules. A conflicting provider lock or unreadable lockfile disables the affected versioned rules. The analyzer never downloads a replacement catalog. Opt-in RPC can use several explicit executables or discover locally installed packages verified against the root lockfile.
- State-dependent computed values, live lookups, module downloads and apply-time checks are outside the static contract. Migration checks compare addresses with declared objects and known instances; move dependency comparisons are budgeted. Resource and import expansion are also budgeted. HCL expression evaluation itself is not a resource sandbox.
- JSON is parsed through the HCL JSON frontend. Native-only AST refinements such as literal-key checks, nested dynamic expansion, virtual comprehensions and output projection through dynamic indices have narrower coverage in JSON.
- The editor's fast index and diagnostic analyzer have different precision. The index is module-local. Full diagnostics and hover latency must be reported separately.
- The bounded syntax cache holds parsed source in process memory. There is no persistent source cache or telemetry. Do not enable plugins on untrusted workspaces.

## Performance

Symbolic diagnosis analyzes the module once in general and once per [case](rules.md#cases), in parallel. The cases dominate the cost, so they share source files, syntax trees and facts derived from syntax, and each case evaluates only the root declarations that depend on the assumed inputs. A property test compares this with evaluating everything. The command sets a garbage collection target of 400 percent, which trades memory for time in a short process. Set `GOGC` to choose another value.

Median wall time and processor time of `tfck diagnose` with cached provider schemas, on an 18-core Apple silicon laptop, before and after this sharing:

| Module | Before | After |
| --- | --- | --- |
| terraform-aws-vpc | 410 ms, 3.3 s CPU | 83 ms, 0.6 s CPU |
| terraform-aws-eks | 357 ms, 2.9 s CPU | 119 ms, 0.8 s CPU |
| google-kubernetes-engine, beta-private-cluster | 496 ms, 4.4 s CPU | 186 ms, 1.7 s CPU |
| avm-res-compute-virtualmachine | 240 ms, 1.8 s CPU | 107 ms, 0.7 s CPU |

To measure or profile the whole command, set `TFCK_BENCH_ROOTS` to a path list of real roots, or leave it unset for a generated module:

```sh
go test ./cmd/tfck -run '^$' -bench BenchmarkDiagnose -benchmem -cpuprofile cpu.out -memprofile mem.out
go tool pprof -top -sample_index=alloc_space mem.out
```

## Verification boundaries

Gobra checks the annotated predicates extracted from production Go. Passing predicates do not establish correctness of the parser, solver, RPC or whole program. Mutation tests require each behavioral change to cause its intended assertion failure. Fuzzing targets parsing, Unicode positions, function evaluation and constraints. Property tests compare definite symbolic findings and collection length bounds at the same source site against generated partial and concrete inputs, including empty collections and duplicate set elements, and check repeatability with warm and cold syntax caches. Each traced virtual instance must have a concrete non-empty witness. Concrete queries also check that the generated comprehensions and nested dynamic blocks run. These are finite witnesses, not a proof for all inputs. The expansion property checks for `TFCK_COUNT`, `TFCK_KEYS` or `TFCK_APPLY_KEYS` before a sampled concrete expansion fails. A known invalid collection or key is a separate case: it already receives a definite `TFCK_EACH` or `TFCK_KEY` error, not a redundant deferral. An explicit null collection or string-set key still fails in both concrete profiles; its speculative symbolic warning is strict-only. See the [module trials](trials.md), [provider validation notes](../internal/provider/README.md) and [editor measurements](../internal/lsp/README.md).

## Agent inspection

Run `tfck debug DIR` for the internal trace. The result is a snapshot, not a persistent identity service. An address names a declaration, iteration binding or assignment. Repeated assignment and binding nodes share a one-based instance ordinal within that expansion. Virtual representatives are labeled. Iteration bindings do not serialize key values. Unmarked object types show valid attribute identifiers, including keys represented as object attributes. Module invocations can repeat addresses across separate expansions.

Input nodes record whether the source was symbolic, an assignment, an omitted default, a default selected by null, or a missing required value. Nullability and knownness are separate. A non-null string can still have an unknown value. A null string is known. Marked nodes omit their origin and redact the type. An expression query has its own node. Edges represent discovered dependencies. They do not establish path reachability.

## Editor input isolation

Each diagnostics request captures configuration and input overlays together. A zero-byte open document supersedes its disk copy. Closed documents return to disk state. Open configuration buffers can satisfy relative module references, including sibling directories and directories not yet saved. A configuration edit rechecks open roots because a dependency need not be a descendant.

The configured mode determines diagnostics on module code. Opening another environment file runs a separate concrete pass and publishes only findings in that file. Automatic inputs share Terraform precedence within one pass. Selecting an explicit file overrides automatic inputs. Only predicates referring exclusively to the declared variable can place validation failures on that assignment. Other predicates retain their declaration location.
