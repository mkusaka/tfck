# Provider validation

## Offline input

Use a Terraform provider schema JSON document (format 1.x) captured externally with `terraform providers schema -json`. The analyzer never initializes a working directory. Schemas are indexed by resource type, with `data.` and `ephemeral.` prefixes. Two providers exporting the same name and category are ambiguous and rejected. A type without schema or catalog gets no provider checks.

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

The analyzer expands dynamic blocks before validation. Repeated blocks arrive as tuples, and labeled maps require keyed objects. The registry recursively checks block cardinality and attributes, adds typed nulls for omitted arguments in RPC payloads, and preserves typed unknowns. Unknown nested collections can defer cardinality checks. The registry builds its type table once. Offline validation skips materializing the top-level RPC configuration.

## Optional RPC

Attaching a trusted executable runs arbitrary code with the user's privileges, environment and network access. Use an isolated environment for third-party binaries. This package does not install providers, invoke Configure, read infrastructure or request a plan. The executable itself may perform I/O. Explicit attachment overrides matching offline types. Configure the registry before concurrent reads, keep the attachment context alive, and close only after all requests finish.

The magodo client handles plugin startup, schema and identity discovery. A raw protocol adapter sends MessagePack validation requests for managed resources and data sources. Direct path decoding handles pointer and value attribute steps. Diagnostic text, map keys, set elements and process output are withheld because they may disclose values. Multiple identical sanitized findings collapse to one. Validation times out after ten seconds and reports an incomplete check. The integration script checks executable SHA-256 digests for Linux amd64 local 2.5.3 and random 3.7.2 (both protocol 5). A test executable serves a protocol 6 resource via the official server library and checks end-to-end validation and redaction.

## Evidence and scope

- `go test ./internal/provider` includes boundary, property, nested wire shape and enumeration tests.
- `go test ./internal/provider -fuzz '^FuzzConstraint$' -fuzztime=20s` exercises numeric conversion.
- `bash internal/provider/mutate.sh` applies Go overlays to production comparisons and requires each mutant to fail a named test. Build failures are rejected.
- `bash internal/provider/prove.sh` runs Gobra on annotated production functions from range.go. It checks inclusive bounds and interval classification under the stated count invariant. JSON decoding, cty, count construction and external plugins are outside this proof.
- `bash internal/provider/integration.sh` requires network access and plugin sockets.
- `go test ./internal/provider -bench BenchmarkValidate -benchmem` measures repeated offline checks without schema I/O.

Cross-provider aliases, provider configuration validators, nested catalog paths, plan modifiers, cloud-side restrictions and unknown dynamic content require additional work. The RPC layer does not claim to prove a plan will succeed.

## Generating catalogs

Run `tfck catalog internal/provider/testdata/aws-manifest.json > catalog.json` from the repository root. Each manifest supplies a provider address, exact version and reviewed resource rules. The generator accepts multiple files, rejects collisions or conflicting versions, compiles regular expressions and validates rules before emitting JSON. It records the provider address, version and SHA-256 of each source file per resource. Input filenames are excluded. The digest tracks changes to the manifest, including formatting. Rebuild after a provider upgrade and review changed constraints. Provenance is informational and does not authenticate a manifest or match the lockfile automatically. Generation combines explicit rules and does not infer undocumented validators from a plugin.

## Data handling and performance notes

Sensitive and write-only schema fields receive a `sensitive` cty mark on resource results. For known nested objects this applies to the affected members. Unknown containers with sensitive descendants are marked conservatively. These marks do not protect a value sent to a trusted plugin for validation.

The initial offline pass scanned every field, including absent optional fields. The registry now indexes fields with a presence requirement once, then checks supplied values and that index. A short Linux amd64 run of BenchmarkValidate on the two-argument SQS fixture measured 5.12 µs before this change and 2.79 µs after, both at 56 B and two allocations per operation. These single 100 ms samples on a shared machine are exploratory. Repeat with longer samples on a stable runner before drawing conclusions about latency.

The official provider server and the client each register protobuf descriptors under the same names. Linking both into one Go test binary caused an initialization panic. The integration test now builds a separate fixture executable. Offline tests use typed protocol adapters and decode cty MessagePack with tftypes, including typed null and unknown values. This checks serialization independently of the plugin handshake.
