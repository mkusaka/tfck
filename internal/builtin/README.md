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
