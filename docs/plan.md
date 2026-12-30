# tfck engineering plan

Goal: find configuration errors before planning, without state, credentials or backend initialization. A successful partial check must remain distinguishable from a complete check.

| Stage | Deliverable | Evidence required |
|---|---|---|
| P0 | Go baseline and Terraform 1.15 compatibility inventory | Differential probes, protocol 5 and 6 fixtures |
| P1 | Symbolic and concrete CLI analysis | Unknown elements, validation and redaction tests |
| P2 | Module instances and provider diagnostics | Source mapping and real validation RPCs |
| P3 | Function coverage and JSON configurations | Inventory, aliases and offline fixtures |
| P4 | Machine output and performance | Stable diagnostics, mutation tests and benchmarks |
| P5 | Distribution | Checksums, dependencies, support matrix and release checks |
| P6 | Editor | Overlay, cancellation and incremental equivalence tests |

## Decisions

Use Go for the public HCL, cty and provider ecosystem. Keep the analysis graph independent from both the editor and the provider transport. Reimplement missing semantics from observable behavior and public specifications. Avoid Terraform internal packages. Treat provider execution as an explicit trust decision. Keep raw values out of debug nodes.

Build vertical slices across all stages first. Reassess the boundaries after integration. Record unsupported cases and failing gates before considering a release.

## Integration record

The first pass established all seven stages before the [architecture review](architecture.md). Subsequent passes addressed nullability, cross-file traces, protocol isolation, syntax reuse and performance. Keep separate evidence for each release gate.

| Stage | Implemented evidence | Release boundary |
| --- | --- | --- |
| P0 | Go 1.27.5 build, Terraform 1.15.0 oracle and complete name inventory | Recheck every compatibility upgrade |
| P1 | Symbolic and concrete CLI checks, strict profile and input diagnostics | See [nullability](nullability.md) and [rules](rules.md) |
| P2 | Local modules, projections, schema and catalog checks, real local provider code over gRPC v5/v6 | Verify the official plugin lifecycle on each candidate platform |
| P3 | Native HCL, HCL JSON, installed modules, 119 names and aliases | See [function differences](../internal/builtin/README.md), including six runtime-dependent cases and exact gzip fixtures |
| P4 | [Report schema](diagnostics.schema.json), [debug schema](debug.schema.json), SARIF, exceptions, performance and trial scripts | Trace format can evolve. Coverage is scoped to enumerated checks |
| P5 | Repeated Linux amd64 artifact builds, notices, checksums, smoke tests and [three public trials](trials.md) | [Candidate packaging](release.md) is separate from release approval |
| P6 | Incremental index, cancellation, nullability hover, overlays, trace parity and [latency checks](../internal/lsp/README.md) | Native non-Linux execution and hosted CI remain independent gates |

### Verification

- Run `go test ./...`, `go vet ./...` and `go test -race -shuffle=on ./...` on a runner with a C compiler for the race detector. The CI workflow contains the bounded fuzz targets.
- Run `TFCK_PROPERTY_CASES=5000 go test ./internal/analysis -run '^TestSymbolicProperties$' -count=1 -v` for 20,000 synthetic module and input sets across four logged seeds. Set `TFCK_TERRAFORM` to a Terraform 1.15 or newer executable to enable the provider-free `TestSymbolicTerraformValidate` comparison.
- Run `bash internal/provider/prove.sh` and `bash internal/provider/mutate.sh`. [Proof scope and limitations](../internal/provider/README.md) describe 12 production functions and 42 postconditions, including block cardinality, package verification, redaction of provider details and both expansion decisions. The mutation suite detects 45 intentional changes.
- Run `python3 scripts/lsp_queue.py` and `python3 scripts/nullability.py`. Install the target Terraform version for the differential. The optional `python3 scripts/schema.py ./tfck` uses Python jsonschema 4.18 or newer and referencing.
- Run `bash scripts/performance.sh` on Linux. The 30-sample local run under Go 1.27.5 measured 650.3 ms cold CLI p95, 16.1 ms edit-to-hover p95, 90.4 ms full diagnostics p95 and 45.3 MiB peak RSS. Results are workload-specific.

### Release evidence

[macOS compatibility on f776fdc](https://github.com/mkusaka/tfck/actions/runs/52785394611/job/163384700370) passed the provider executable lifecycle checks, Terraform oracle, nullability and stdio tests. Local development runs use pipes for the Framework v5/v6 and SDKv2 v5 checks because plugin socket creation is unavailable. All twelve source cases passed.

For each new commit run the [hosted evidence check](release.md) against that exact revision. Pending, skipped, cancelled, incomplete and stale evidence must not authorize a release. Candidate archives from other revisions cannot satisfy these gates.

## Final checks and tuning

All four bounded fuzz targets ran locally on Go 1.27.5. The first analyzer run spent nearly all its time minimizing inputs. Capping minimization at ten iterations enabled 2,736 executions in the next 20-second run. The CI analysis target now uses this cap. Separate runs exercised 14,804 base64 inputs, 5,698 provider constraint inputs and 33,432 Unicode position inputs. No crash was observed in these runs.

The provider validation experiment used the actual local provider source over independent v5 and v6 gRPC processes. The standalone release and editor smoke tests demonstrate Linux amd64 operation. They do not substitute for the hosted plugin integration, cross-platform packaging or an approved release.

## Candidate hardening

- The scalar and collection oracle now includes 172 deterministic cases, plus runtime checks. Exact gzip fixtures run against the Terraform 1.15.0 console.
- Editor checks include in-memory JSON and variable files, lockfile changes, module overlays and randomized fresh-versus-incremental comparisons. The analyzer shares immutable literal declarations across revisions when tracing is off.
- The 10,000-declaration workload now enforces the 100 ms local edit budget on both hover and full diagnostics. A 30-sample development run after optimization measured 1466.8 ms cold p95, 51.9 ms hover p95, 91.0 ms diagnostics p95 and 44.5 MiB peak RSS. Host load varied between runs.
- Candidate tests check both profiles and both evaluation modes on three public modules, then inject known errors. The three compatible symbolic p95 times were 1458.3 ms for VPC, 663.4 ms for security group and 571.2 ms for network over 30 cold processes each.

## Final regression coverage

The CLI golden reports under `cmd/tfck/testdata` preserve the entire queue diagnostic payload, including stable IDs, source spans, related ranges and reasons for deferral. Unknown and empty expansions differ. Empty expansions skip runtime evaluation but still reject undeclared variables inside `try` and `can`. The provider-free Terraform comparison exercises both zero count and an empty map.

The stricter performance check measured 822.1 ms cold p95, 28.4 ms hover p95, 86.8 ms full diagnostics p95 and 42.3 MiB peak RSS in a subsequent 30-sample development run. All ten mutations were killed. Recent 15-second single-worker runs exercised 1,153 analysis inputs, 10,132 editor inputs, 23,213 builtin inputs and 8,780 provider inputs. The editor parity suite also checks truncated HCL and JSON, lockfile changes and 96 randomized revisions.

A separate platform workflow on the validation branch requests Ubuntu x86-64 and ARM64 and macOS. It can provide additional plugin lifecycle evidence. Only the main workflows for the chosen commit count toward release approval.


After the transport changes, a 30-sample run measured 948.2 ms cold p95, 23.3 ms hover p95, 51.8 ms diagnostic p95 and 42.4 MiB peak RSS. Regression tests cover an idle read interrupted by cancellation and the ordering of final replies and diagnostics on shutdown. Release verification checks artifact creation within the successful packaging attempt and compares complete checksum manifests across separate staging trees.

## Hosted verification and packaging corrections

At [668ab28](https://github.com/mkusaka/tfck/actions/runs/52786093774) the Linux compatibility, test and proof jobs passed. Linux measured 30.7 ms cold p95, 1.3 ms hover p95, 16.6 ms full diagnostics p95 and 43.0 MiB peak RSS on the 10,000-declaration fixture. Four fuzz targets completed 184,566 executions and all ten mutations were detected. The hosted proof reported zero errors for both packages.

The [candidate packaging job](https://github.com/mkusaka/tfck/actions/runs/52786093722/job/163387099552) reproduced and inspected all six archives. Cold p95 across thirty processes measured 27.4 ms on VPC, 6.3 ms on security group and 12.5 ms on network. An earlier [Windows smoke job](https://github.com/mkusaka/tfck/actions/runs/52781999511/job/163391064357) failed before invoking tfck because the runner lacked unzip. The workflow now uses the same Python installation for archive verification, ZIP extraction and stdio tests. Each new revision still requires a fresh release gate.
