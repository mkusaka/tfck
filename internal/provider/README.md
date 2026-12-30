# Provider validation

## Offline input

Use a Terraform provider schema JSON document (format 1.x) captured externally with `terraform providers schema -json`. The analyzer never initializes a working directory. Schemas are indexed by resource type, with `data.` and `ephemeral.` prefixes. Two providers exporting the same name and category are ambiguous and rejected. `terraform_data` and `data.terraform_remote_state` have built-in Terraform 1.15 schemas when no snapshot supplies them. The schema does not read state or resolve state outputs. A type without schema or catalog gets no provider checks.

The [AWS schema](testdata/aws-schema.json) and [catalog](testdata/aws-catalog.json) are small hand-written SQS examples. Both are partial. Use a full schema and a catalog reviewed against the selected provider version for real projects. Catalog version 1 is the file format version. It does not select a provider version.

Catalog rules run on top-level arguments even without a schema. Their names match the following JSON keys.

| kind | parameters | semantics |
| --- | --- | --- |
| integer_range | min, max | Inclusive signed 64-bit integer bounds, omitted bounds default to zero |
| regex | pattern | Go regexp search on the converted string |
| enum | values | Allowed strings |
| conflicts_with | fields | The subject excludes each listed field |
| required_with | fields | Any listed field requires the subject |
| exactly_one_of | fields | Exactly one of the subject and the listed peers must be present |
| at_least_one_of | fields | At least one of the subject and the listed peers must be present |

Null counts as absent. A non-null refinement establishes presence even when its concrete value is unknown. Counts span the minimum and maximum number of present arguments. A definite violation is an error. An uncertain violation is deferred. Catalog rules supplement the public schema, which does not encode arbitrary validator code.

The analyzer expands dynamic blocks before validation. When a collection has an unknown count, the registry checks a representative alongside any real blocks without counting the representative toward minimum or maximum limits. The count check reports `TFCK-V005` if no possible count meets both limits, including when the minimum exceeds a positive maximum. It defers with `TFCK-V008` if some counts meet the limits and some do not. If every possible count meets the limits, it stays silent. RPC payloads include representatives and typed nulls for omitted arguments. An RPC error with no path or a path ending at a block of unknown count is deferred; an error inside one remains an error with possible certainty. Offline validation skips materializing the top-level RPC configuration.

## Optional RPC

`--provider-validation rpc` opts into provider execution; `--offline` forbids it. Without `--provider-bin`, tfck reads the root `.terraform.lock.hcl` and looks for each selected version under `.terraform/providers/HOST/NAMESPACE/TYPE/VERSION/OS_ARCH`. `TF_DATA_DIR` replaces `.terraform`; relative values are resolved against the root module. Package directories may be symlinks into a plugin cache. Discovery requires a readable package that matches a locked `h1:` directory hash and contains exactly one matching executable. Zip-only `zh:` hashes cannot verify unpacked packages: run `terraform init` to populate the platform hash, or explicitly pass a trusted `--provider-bin FILE`.

Repeat `--provider-bin` to use only the named executables, without lockfile hash verification. Providers start concurrently. A discovered provider that cannot be verified or started is reported on stderr by address, and the other providers remain available. A missing or invalid lockfile prevents discovery; an explicit startup failure also exits 2. Live schemas override matching offline types. Version pins affect reviewed catalog rules, not live connections. Close the owning registry after all requests finish to shut down its providers.

A hash verifies package contents against the lockfile, not who supplied either one. Only use RPC with a trusted lockfile and stable installation paths, and preferably in an isolated environment. Providers run arbitrary code with the user's privileges, environment and network access. tfck does not install providers, invoke Configure, read infrastructure or request a plan. The executable itself may perform I/O.

In symbolic mode, tfck can also [test witnesses from input validation](../../docs/rules.md#comparing-input-validation-with-provider-constraints) against the same RPC. A probe keeps the same nested blocks as the baseline, including representatives. RPC failures, warnings, deferred findings, possible errors and errors without an exact argument path do not count as witness rejections.

The magodo client handles plugin startup, schema and identity discovery. A raw protocol adapter sends MessagePack validation requests for managed resources and data sources. Direct path decoding handles pointer and value attribute steps. Diagnostic text, map keys, set elements and process output are withheld because they may disclose values. Multiple identical sanitized findings collapse to one. Validation times out after ten seconds and reports an incomplete check. The integration script checks pinned release archive SHA-256 digests before extraction on Linux amd64, Linux arm64 and macOS arm64 for local 2.1.0 (SDKv2), local 2.5.3 and random 3.7.2 (Framework), all using protocol 5. Separate registries isolate the two releases that export the same resource name. A test executable serves a protocol 6 resource via the official server library and checks end-to-end validation, redaction and deferral after a plugin exits mid-request. An offline subprocess test covers cancellation before startup and invalid handshake output while preserving the preloaded registry.

## Evidence and scope

- `go test ./internal/provider` includes boundary, property, nested wire shape and enumeration tests.
- `go test ./internal/provider -fuzz '^FuzzConstraint$' -fuzztime=20s` exercises numeric conversion.
- `bash internal/provider/mutate.sh` applies Go overlays to production comparisons and requires each mutant to fail a named test. Build failures are rejected.
- `bash internal/provider/prove.sh` runs Gobra with overflow checking on the annotated production functions listed below. JSON decoding, cty, count construction and external plugins are outside these proofs.
- `bash internal/provider/integration.sh` requires network access and plugin sockets. It builds the CLI and invokes `diagnose` against an isolated module with the local provider. The cases require exit 0 for valid permissions, exit 1 and a line-specific `TFCK-V010` for invalid permissions, exit 2 for an unavailable executable and exit 3 under `--require-complete` for a fixture that terminates during validation. The checks reject leaked fixture values, absolute module or executable paths and extra files in the module directory.
- `go test ./internal/provider -bench BenchmarkValidate -benchmem` measures repeated offline checks without schema I/O.

Cross-provider aliases, provider configuration validators, nested catalog paths, plan modifiers and cloud-side restrictions require additional work. A single-block RPC field can carry only one instance, so a real block takes precedence over a representative there. RPC paths omit element indices and keys; a finding inside a mixed repeated block can be marked possible even if it came from a real element. The RPC layer does not claim to prove a plan will succeed.

## Generating catalogs

Run `tfck catalog internal/provider/testdata/aws-manifest.json > catalog.json` from the repository root. Each manifest supplies a provider address, exact version and reviewed resource rules. The generator accepts multiple files, rejects collisions or conflicting versions, compiles regular expressions and validates rules before emitting JSON. It records the provider address, version and SHA-256 of each source file per resource. Input filenames are excluded. The digest tracks changes to the manifest, including formatting. Rebuild after a provider upgrade and review changed constraints. Analysis compares manifest provider addresses and exact versions with the root `.terraform.lock.hcl`, including for local child modules. A different version disables the affected catalog rules, including validation comparisons, and emits deferred `TFCK-V011` on affected resources. A lockfile that cannot be read or parsed, or that has duplicate provider selections, defers all versioned catalog checks. Schema checks and live RPCs remain active. Without a matching provider address, without a lockfile, or with an unversioned catalog, tfck continues to use the supplied rules. The `constraints` command applies the same selection for `--root` and rejects queries against a blocked catalog. A drift diagnostic includes the reviewed provider address and version. Independent schema errors remain visible without stale catalog attribution. Pin comparison does not authenticate the manifest, plugin or schema. Generation combines explicit rules and does not infer undocumented validators from a plugin.

## Data handling and performance notes

Sensitive and write-only schema fields receive a `sensitive` cty mark on resource results. For known nested objects this applies to the affected members. Unknown containers with sensitive descendants are marked conservatively. These marks do not protect a value sent to a trusted plugin for validation.

The initial offline pass scanned every field, including absent optional fields. The registry now indexes fields with a presence requirement once, then checks supplied values and that index. A short Linux amd64 run of BenchmarkValidate on the two-argument SQS fixture measured 5.12 µs before this change and 2.79 µs after, both at 56 B and two allocations per operation. These single 100 ms samples on a shared machine are exploratory. Repeat with longer samples on a stable runner before drawing conclusions about latency.

Run `go test ./internal/provider -run '^$' -bench BenchmarkLargeSchema -benchtime=600ms -count=3 -cpu=2` for 1,000 synthetic resource types with 40 fields each. On Go 1.27.5 Linux amd64, the original load allocated about 45.0 MB in 419,000 allocations. A primitive-only decoding shortcut reduced that to 28.9 MB in 227,000 allocations. The selected implementation delegates all type parsing to cty and caches up to 128 descriptions of 64 bytes or fewer per load. It allocated about 20.5 MB in 107,000 allocations. Subsequent sparse validation used zero allocations. The measurements report cumulative allocated bytes. Peak memory was not measured. Timing varied substantially under concurrent load. The parity test compares the decoded provider schema with terraform-json across the cache capacity boundary, long nested types and invalid input.

The official provider server and the client each register protobuf descriptors under the same names. Linking both into one Go test binary caused an initialization panic. The integration test now builds a separate fixture executable. Offline tests use typed protocol adapters and decode cty MessagePack with tftypes, including typed null and unknown values. This checks serialization independently of the plugin handshake.

## Proof reproducibility

The verifier image is pinned by its manifest digest from [the upstream build](https://github.com/viperproject/gobra/actions/runs/50107929674). To use the same binaries without Docker, set `GOBRA_JAR` and `Z3_EXE` to absolute locations for the trusted Gobra assembly and Z3 4.16.0, then run `bash internal/provider/prove.sh` with Java 21. The script extracts the annotations from Go and requires the verifier to report zero errors. It covers 11 production functions and 41 postconditions; the mutation suite kills 42 intentional changes.

| Function | Verified contract | Assumptions |
| --- | --- | --- |
| `useDefault` | Omission selects a declared default. Explicit null selects it only on a non-nullable input. A supplied non-null value always wins. | The caller distinguishes a supplied null from an unknown value |
| `inRange` | Both endpoints are included | Signed 64-bit arguments |
| `cardinality` | Classifies exactly-one and at-least-one counts as definite error, deferred or valid | Non-negative ordered count interval |
| `conditionalPresence` | Classifies conflicts and conditional requirements for a subject and its peers | Definite presence implies possible presence, peer count interval is ordered and non-negative |
| `tightenBounds` | Returns the exact, non-widening intersection over `int64`, without overflow; ties update endpoint provenance | One normalized comparison with an `int64` endpoint |
| `integerRangeWitness` | Returns an explicit validation endpoint rejected by the catalog, preferring the upper endpoint; if both endpoints are known, silence means both are in range | Nonempty validation interval and an ordered catalog range |
| `shouldWarnProbe` | Warns exactly when the uncancelled probe completed and rejected the argument, and a complete baseline did not reject it | The caller classifies diagnostics and cancellation |
| `blockCardinality` | Fails iff no possible count satisfies the limits, stays silent iff all satisfy them, and defers iff both satisfying and violating counts exist | A finite count interval is ordered. An unknown count has no upper bound; a zero schema maximum means unlimited. Counts in the contract are mathematical integers, even above `uint64` |
| `providerPackageFailure` | Allows execution iff all four checks pass: locked `h1:` present, hash matches, exactly one executable, package readable. Otherwise returns the first applicable rejection reason | The caller derives the four facts; the proof does not cover file discovery, hashing, path stability or process launch |
| `countExpansionDecision` | Warns iff unambiguously apply-dependent; independently defers iff ambiguous or validity is unproven; silence iff classified as plan-known and proven valid | The caller classifies dependencies and proves count validity |
| `keysExpansionDecision` | Same classification for keys; silence requires plan-known keys and a proven map, object or string-set type | The caller classifies dependencies and types, and handles known or invalid keys separately |

The interval tests enumerate small domains and cover signed and unsigned extremes. The finite decision tests enumerate flag combinations and dependency states. Proofs cover the decisions, not count construction, HCL extraction, endpoint source locations, diagnostic classification or RPC dispatch.

An additional local transport experiment built the HashiCorp local 2.5.3 provider source using plugin framework 1.16.1 in a separate process. Anonymous pipes connected its gRPC server to each client protocol because the test environment disallowed plugin sockets. Both protocol 5 and 6 retrieved the schema and accepted valid, null and unknown file permissions. Both rejected the invalid octal mode `9999` with the path `file_permission`. The initial experiment used a temporary harness. The reusable wire.sh overlay reproduced all eight cases under Go 1.27.5. A separate process built local 2.1.0 with its original vendored SDK v2.4.3. It uses the same `schema.NewGRPCProviderServer` adapter as the release entry point. The four protocol 5 cases also passed with the SDK, including the attribute path on rejection. The normal executable discovery and handshake still require the integration job.

## Provider acceptance matrix

| Check | What it exercises | What remains outside its scope |
| --- | --- | --- |
| Schema unit tests | Required, computed, nested list, map, set, group and single values, typed nulls and sensitivity | Plugin-side validation and configuration |
| Adapter tests | Protocol 5 and 6 resource and data requests, independent MessagePack decoding, severity and path filtering | Process startup and transport |
| Wire checks | HashiCorp local 2.1.0 (SDKv2, protocol 5) and 2.5.3 (Framework, protocols 5 and 6) over gRPC in separate processes | Stock binary handshake and other providers |
| Linux amd64, Linux arm64 and macOS arm64 integration | Pinned local and random executables for protocol 5, a controlled test server for protocol 6, actual plugin startup | Real protocol 6 provider binary, other host platforms and cloud APIs |

To rerun the pipe experiment, point `LOCAL_PROVIDER_SOURCE` at a trusted checkout of [local v2.5.3](https://github.com/hashicorp/terraform-provider-local/tree/v2.5.3) and run `bash internal/provider/wire.sh`. For SDKv2, point the same variable at [local v2.1.0](https://github.com/hashicorp/terraform-provider-local/tree/v2.1.0) and run `bash internal/provider/wire.sh sdk`. The scripts need Go, Python 3 and the module dependencies. The script uses a Go overlay to replace the upstream entry point during compilation and separate temporary module files. It leaves the provider checkout and tfck module files unchanged. Treat the checkout as executable code. Alternatively, run `bash internal/provider/wire-ci.sh` to download both versioned source archives and check pinned SHA-256 digests before extraction. The Framework and client builds use read-only module resolution. The 2021 SDK release predates module graph pruning. Current Go rejects its old vendor manifest in module mode. The SDK server alone builds under an isolated GOPATH using only the bundled vendor tree. Both scripts run external code in child processes. Neither script is part of the shipped analyzer. The source test exercises the provider's validation code under both protocol versions. The separate integration script covers negotiation with unmodified release executables.

The production CLI only links client libraries. Neither the framework experiment nor the server fixture runs during release packaging. The release script collects runtime module licenses for all targets, including the terraform-json replacement. Verify the selected provider binary and trust boundary separately. A complete RPC response may omit checks until inputs are known, credentials are configured or planning occurs. An accepted unknown value is not proof of a valid concrete configuration.

### Distribution review

A Go 1.27.5 dependency inventory for the CLI across Linux, macOS and Windows on amd64 and arm64 found 27 external runtime modules. Each had a root license file matching the release script's collection patterns. The resolved graph includes `magodo/terraform-client-go` and `magodo/terraform-json` (the replacement for `hashicorp/terraform-json`). Those modules, Terraform Plugin Go, HCL and go-plugin include MPL 2.0 license files. The gRPC module includes an Apache license and a separate notice. Keep the replacement module's version and notices in the review.

Before distribution, compare the archived notices with the exact dependency graph and review file-level terms, any modifications and applicable source availability obligations. A root license inventory alone cannot establish redistribution clearance. Provider executables and temporary framework test builds are outside the CLI archive. Review them separately if packaging them in another distribution.
