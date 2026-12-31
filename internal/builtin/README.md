# Static function evaluation

The canonical function inventory tracks Terraform 1.15.0. Registration covers 119 names. A registered name does not imply exact value parity. The analyzer uses cty values to retain the difference between an unknown string, an unknown set of strings, and a value whose type is unknown. This lets a set conversion constrain both `each.key` and `each.value` even when the elements cannot be evaluated.

## Design

- Use the public cty standard library for operations with matching semantics, HCL's lazy `try` and `can`, HCL type expressions for `convert`, and go-cty-yaml for YAML. No Terraform executable is needed during analysis.
- Keep Terraform-specific semantics in small adapters. In particular, HCL collections and strings have different length rules. A missing object key can select a different result type in `lookup`. Conversion to a set may unify a tuple's element types.
- Defer host-dependent paths, clocks, random identifiers, password hashing, and private-key decryption to typed unknown values. Decryption is never attempted. An empty root disables file access. Only regular files up to 4 MiB are read. Relative paths are interpreted against the analysis root, including in child modules. `path.module` is relative to that root and can start with `../`. An external local module can read within its own directory as well as within the analysis root. Other outside paths and symlink escapes stay deferred. Filesystem contents and evaluation results can be sensitive, so consumers must avoid logging values or raw HCL diagnostics.
- Evaluate templates with an isolated context, without recursive template functions. A single interpolation in `templatefile` preserves its result type. `templatestring` converts to string, excludes filesystem functions and omits some expression provenance checks. Dynamic values, paths, and invalid argument diagnostics can diverge from Terraform.
- CIDR functions accept zero-padded IPv4 octets and prefix lengths as decimal. Oracle fixtures cover IPv4-mapped IPv6 networks and negative subnet numbers. Terraform 1.15.0 can return a subnet outside the starting network for a negative number. For example, `cidrsubnet("10.0.1.192/26", 2, -3)` evaluates to `"0.0.0.48/28"`.
- The evaluator is intended for static analysis of ordinary configuration. It is not a sandbox. Use external resource limits when accepting untrusted inputs, particularly for collection products and format expansions.

## Validation

Run `go test ./internal/builtin` from the repository root. The suite checks the function inventory, type propagation, generated inputs for set idempotence and fuzz seeds for base64 round trips and property checks for gzip framing. Run `sh internal/builtin/differential.sh` to compare expression results against Terraform 1.15.0 in isolated console processes. Set `TFCK_TERRAFORM` to override the executable. This comparison uses JSON, so tests for type fidelity run separately.

Use `go test -run '^$' -bench . -benchmem ./internal/builtin` to measure environment construction and conversion overhead.

## Results and trade-offs

The Terraform 1.15.0 oracle agreed on all 172 deterministic JSON fixtures with Go 1.27.5, including malformed argument probes and four exact `base64gzip` strings. The gzip fixtures cover empty, ASCII, UTF-8 and multi-window inputs. An earlier experiment with Go 1.27's standard compressor produced different bytes for the same payload. The evaluator now uses a [pinned Go DEFLATE writer](flate125/README.md) with an explicit sync flush. The fixtures exercise selected cases only.

### Runtime-dependent functions

The analyzer retains a non-null string type for successful calls that require runtime information. It never substitutes the analyzer's clock or working directory.

| Function | Static behavior | Terraform oracle |
| --- | --- | --- |
| `abspath` | Clean explicit absolute paths. Defer relative paths because the working directory may differ from the module directory. | Check the basename without exposing a host path. |
| `timestamp`, `uuid` | Defer clock and random values. | Check the lengths of generated strings. |
| `plantimestamp` | Defer until a plan exists. | Evaluate a local with `console -plan` in a provider-free fixture because the console prompt lacks this function. |
| `bcrypt` | Validate arity, the 72-byte limit and integral cost up to 31. Defer salted hashes. | Compare invalid calls through `can` and check output length at cost 4. |
| `rsadecrypt` | Reject invalid base64 or a missing PEM start marker. Retain a sensitive unknown for potential plaintext. No key parsing or decryption occurs. | Compare malformed input through `can` without supplying private keys. |

After reviewing the evaluator, we moved root-independent function descriptors into immutable tables initialized with `sync.OnceValue`. A module receives its own map. Template contexts are constructed only when first used. `matchkeys` now indexes unified keys once instead of scanning the search list for every element.

One Linux amd64 sample with Go 1.25.6 and one scheduler thread measured 13,928 bytes and 77 allocations per canonical map construction, and 2,920 bytes and 90 allocations per conversion of a two-string tuple to a set. These are observations on a shared runner. Re-measure on the same hardware when comparing revisions.
