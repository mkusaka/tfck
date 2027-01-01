# False alarms

Valid Terraform must not report an error. This is the record of each time it did: what was reported wrongly, why, and what keeps it from coming back. Add a row when you fix another one, with the smallest configuration that shows it and no names from private code.

Most came from a second form of the same code that one check did not know. So first look for the place where all checks read the code, and only then for the check that complained.

| Valid configuration | Reported | Cause | Found by | Guard |
| --- | --- | --- | --- | --- |
| A `dynamic` block in a JSON file | Unsupported argument `dynamic`, undeclared iterator | Nested blocks in JSON were read as arguments. They now become native blocks by the provider's schema | Trying what the documentation claimed | `TestMeta`, `TestJSONBlocks` |
| `condition = tostring(var.n >= 0)`, with a known `n` | Failed validation | Terraform converts the text "true" to a boolean | Unnoticed mutations, then `TestTerraformCrosscheck` by itself | `TestConditionFromText` |
| `port = try(var.m["b"], 80, 70000)` | 70000 is out of range | Only the first argument of `try` was asked whether it can fail | Unnoticed mutations, then `TestTerraformCrosscheck` by itself | `TestReachableValues` |
| `[for resource in [resource.terraform_data.a] : resource.id]` | Unsupported attribute `terraform_data` | The iterator hid the long form in its own collection too | Unnoticed mutations | `TestIteratorNamedResource` |
| An ephemeral value for a write-only argument inside a map | Ephemeral value needs a write-only argument | The key of the map was taken for an argument name | A test for another bug | `TestWriteOnlyInMap` |
| `local.all["*"].port` | The value of another entry is out of range | `*` was also the internal mark for any key | Unnoticed mutations | `TestReachableValues` |
| `lookup(local.sizes, var.env, {}).label` where the validation of `env` permits only existing keys | The default has no attribute `label` | The validation was not considered | Unnoticed mutations | `TestFindingsThatTerraformConfirms` |
| `resource.terraform_data.a` instead of `terraform_data.a` | Undeclared reference | The long form was unknown | Survey of public modules | `TestPublishedModulePatterns` |
| `lookup` in an object with a default of another type, or next to a sensitive attribute | Type error, sensitive output | `lookup` was treated as a function on maps, whose elements have one type and share their marks | Survey of public modules | `TestPublishedModulePatterns` |
| `fileset(path.module, "/*.tf")` | No files, so later findings were wrong | The slash made the pattern absolute, but Terraform joins it to the directory | Survey of public modules | `TestTerraformDifferential` |

## How to look for more

- `go test ./internal/crosscheck` compares generated configurations with an equivalent form and with Terraform. A weekly workflow runs it for longer from another seed. If it cannot produce a kind of code, it cannot find its bugs: the `dynamic` blocks above were missing from its generator. So extend the generator with each fix.
- Compare the findings before and after a change on many public modules. A change to `coalesce` once passed all tests and added about a thousand false errors there; it was corrected before it was merged.
- Check a doubtful finding with `terraform validate`, or `terraform plan` on a copy that needs no credentials. Do not trust a claim about Terraform without running it.
