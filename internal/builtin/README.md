# Static function evaluation

The canonical function inventory is that of Terraform 1.15 to 1.17. Registration covers 119 names. A registered name does not imply exact value parity. The analyzer uses cty values to retain the difference between an unknown string, an unknown set of strings, and a value whose type is unknown. This lets a set conversion constrain both `each.key` and `each.value` even when the elements cannot be evaluated.

## Design

- Use the public cty standard library for operations with matching semantics, HCL's lazy `try` and `can`, HCL type expressions for `convert`, and go-cty-yaml for YAML. No Terraform executable is needed during analysis.
- Keep Terraform-specific semantics in small adapters. In particular, HCL collections and strings have different length rules. A missing object key can select a different result type in `lookup`. Conversion to a set may unify a tuple's element types.
- Defer host-dependent paths, clocks, random identifiers, password hashing, and private-key decryption to typed unknown values. Decryption is never attempted. An empty root disables file access. Only regular files up to 4 MiB are read. Relative paths are interpreted against the analysis root, including in child modules. `path.module` is relative to that root and can start with `../`. An external local module can read within its own directory as well as within the analysis root. Other outside paths and symlink escapes stay deferred. Filesystem contents and evaluation results can be sensitive, so consumers must avoid logging values or raw HCL diagnostics.
- Evaluate templates with an isolated context, without recursive template functions. A single interpolation in `templatefile` preserves its result type. `templatestring` converts to string, excludes filesystem functions and omits some expression provenance checks. Dynamic values, paths, and invalid argument diagnostics can diverge from Terraform.
- Negative new bits in `cidrsubnet`, which Terraform accepts, give an unknown result. CIDR functions accept zero-padded IPv4 octets and prefix lengths as decimal. Oracle fixtures cover IPv4-mapped IPv6 networks and negative subnet numbers. Terraform 1.15.0 can return a subnet outside the starting network for a negative number. For example, `cidrsubnet("10.0.1.192/26", 2, -3)` evaluates to `"0.0.0.48/28"`.
- The evaluator is intended for static analysis of ordinary configuration. It is not a sandbox. Use external resource limits when accepting untrusted inputs, particularly for collection products and format expansions.

- Cty does not evaluate a call with an unknown argument. [Checks](partial.go) for such calls report those that fail for every value of it, such as `timeadd(timestamp(), "7d")` or `concat(var.list, var.text)`. They look only at the known arguments and at types, never at a sample for the unknown value: a sample can fail by itself.

## Validation

`TestPartialCalls` calls each function with combinations of sample arguments, and again with some of them unknown. An error about the partial call must mean that all complete calls fail. With `-v` it lists calls that might always fail without an error, as candidates for a check.

A function that is wrong in the same way for known and unknown arguments passes that test. `TestTerraformSamples` therefore gives the samples, and random changes of them, to Terraform as well and compares values and failures. About 4,000 calls take a few seconds. CI runs more of them from another seed for each push.

Run `go test ./internal/builtin` from the repository root. The suite compares results with values that the Terraform 1.15.0 console printed, and checks the function inventory, type propagation, generated inputs for set idempotence and fuzz seeds for base64 round trips and property checks for gzip framing. Run `sh scripts/differential.sh` to compare expression results against Terraform 1.15.0 in isolated console processes. Set `TFCK_TERRAFORM` to override the executable. This comparison uses JSON, so tests for type fidelity run separately.

Use `go test -run '^$' -bench . -benchmem ./internal/builtin` to measure environment construction and conversion overhead.

## Results

Terraform 1.15.0 and 1.17.3 give the same results for all deterministic fixtures, including malformed arguments and exact `base64gzip` strings. Those need the [DEFLATE writer of an older Go](flate125/README.md), because the compressor of Go 1.27 produces other bytes. The fixtures exercise selected cases only.

### Runtime-dependent functions

The analyzer retains a non-null string type for successful calls that require runtime information. It never substitutes the analyzer's clock or working directory.

| Function | Static behavior | Terraform oracle |
| --- | --- | --- |
| `abspath` | Clean explicit absolute paths. Defer relative paths because the working directory may differ from the module directory. | Check the basename without exposing a host path. |
| `timestamp`, `uuid` | Defer clock and random values. | Check the lengths of generated strings. |
| `plantimestamp` | Defer until a plan exists. | Evaluate a local with `console -plan` in a provider-free fixture because the console prompt lacks this function. |
| `bcrypt` | Validate arity, the 72-byte limit and integral cost up to 31. Defer salted hashes. | Compare invalid calls through `can` and check output length at cost 4. |
| `rsadecrypt` | Reject invalid base64 or a missing PEM start marker. Retain a sensitive unknown for potential plaintext. No key parsing or decryption occurs. | Compare malformed input through `can` without supplying private keys. |
