# Static function evaluation

The canonical function inventory tracks Terraform 1.15.0. Registration covers 119 names. A registered name does not imply exact value parity. The analyzer uses cty values to retain the difference between an unknown string, an unknown set of strings, and a value whose type is unknown. This lets a set conversion constrain both `each.key` and `each.value` even when the elements cannot be evaluated.

## Design

- Use the public cty standard library for operations with matching semantics, HCL's lazy `try` and `can`, HCL type expressions for `convert`, and go-cty-yaml for YAML. No Terraform executable is needed during analysis.
- Keep Terraform-specific semantics in small adapters. In particular, HCL collections and strings have different length rules. A missing object key can select a different result type in `lookup`. Conversion to a set may unify a tuple's element types.
- Defer host-dependent paths, clocks, random identifiers, password hashing, and private-key decryption to typed unknown values. Decryption is never attempted. An empty root disables file access. With an explicit root, only contained regular files up to 4 MiB are read. Relative paths are interpreted against that root. Filesystem contents and evaluation results can be sensitive, so consumers must avoid logging values or raw HCL diagnostics.
- Evaluate templates with an isolated context, without recursive template functions. Template evaluation conservatively approximates non-string outputs and omits some expression provenance checks. Address parsing uses Go's strict IP syntax. Dynamic values, paths, and invalid argument diagnostics can diverge from Terraform.
- The evaluator is intended for static analysis of ordinary configuration. It is not a sandbox. Use external resource limits when accepting untrusted inputs, particularly for collection products and format expansions.

## Validation

Run `go test ./internal/builtin` from the repository root. The suite checks the function inventory, type propagation, generated inputs for set idempotence and fuzz seeds for base64 round trips. Run `sh internal/builtin/differential.sh` to compare a batch of pure expression results against Terraform 1.15.0 in one isolated console process. Set `TFCK_TERRAFORM` to override the executable. This comparison uses JSON, so tests for type fidelity run separately.

Use `go test -run '^$' -bench . -benchmem ./internal/builtin` to measure environment construction and conversion overhead.

## Results and trade-offs

The Terraform 1.15.0 oracle agreed on all 113 expression values with Go 1.25.6. With Go 1.27.5, 112 matched exactly and one gzip fixture matched after decompression. They exercise 113 canonical functions, including nested calls. The remaining six (`abspath`, `bcrypt`, `plantimestamp`, `rsadecrypt`, `timestamp`, `uuid`) have explicit tests for typed deferral. Matching selected outputs does not establish equivalence on all inputs. The gzip adapter flushes the writer before closing it. The compressor can still choose different valid DEFLATE blocks across Go versions. Run the differential test with `-v` to see both encoded strings for the public hello fixture. The gzip subtest validates base64, decompresses both results, verifies checksums and compares exact payload bytes. Equality checks, hashes of `base64gzip` output and instance keys derived from those hashes can therefore differ from Terraform. Verify byte-dependent results with the target Terraform binary.

After reviewing the evaluator, we moved root-independent function descriptors into immutable tables initialized with `sync.OnceValue`. A module receives its own map. Template contexts are constructed only when first used. `matchkeys` now indexes unified keys once instead of scanning the search list for every element.

One Linux amd64 sample with Go 1.25.6 and one scheduler thread measured 13,928 bytes and 77 allocations per canonical map construction, and 2,920 bytes and 90 allocations per conversion of a two-string tuple to a set. These are observations on a shared runner. Re-measure on the same hardware when comparing revisions.
