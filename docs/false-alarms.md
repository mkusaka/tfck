# False alarms

Valid Terraform must not report an error, and a warning must not claim what cannot happen. This is the record of each time tfck did either: what it said, why, and what keeps it from coming back.

A row belongs here only after both sides were run: Terraform accepts the configuration, or evaluates the expression to the value that tfck denied, and the version before the fix reports it. Use the smallest configuration that shows it, and no names from private code.

Most came from a second form of the same code that one check did not know. So first look for the place where all checks read the code, and only then for the check that complained.

| Valid configuration | Reported | Cause | Found by | Guard |
| --- | --- | --- | --- | --- |
| A `dynamic` block in a JSON file | Errors: unsupported argument `dynamic`, undeclared iterator | Nested blocks in JSON were read as arguments. They now become native blocks by the provider's schema | Trying what the documentation claimed | `TestMeta`, `TestJSONBlocks` |
| `condition = tostring(var.n >= 0)` with a known `n` | Error: failed validation | Terraform converts the text "true" to a boolean | Unnoticed mutations, later `TestTerraformCrosscheck` by itself | `TestConditionFromText` |
| `[for resource in [resource.terraform_data.a] : resource.id]` | Error: unsupported attribute `terraform_data` | The iterator hid the long form in its own collection too | Unnoticed mutations | `TestIteratorNamedResource` |
| An ephemeral value for a write-only argument inside a map | Error: ephemeral values require a write-only argument | The key of the map was taken for an argument name | A test for another bug | `TestWriteOnlyInMap` |
| `resource.terraform_data.a` instead of `terraform_data.a` | Error: unsupported attribute `terraform_data` | The long form was unknown | Survey of public modules | `TestPublishedModulePatterns` |
| `lookup` in an object, with a default of another type or next to a sensitive attribute | Errors: error in function call, sensitive output | `lookup` was treated as a function on maps, whose elements have one type and share their marks | Survey of public modules | `TestPublishedModulePatterns` |
| `tolist(fileset(path.module, "/*.tf"))[0]` | Error: invalid index | The pattern with a slash matched no file | Survey of public modules | `TestTerraformDifferential` |
| `delay_seconds = var.on ? 70000 : 80` where a validation rules out `on = true` | Warning: 70000 can reach the argument | Both arms were followed without asking whether the validations of the inputs permit the condition | A review of the source | `TestReachableValues` |
| `delay_seconds = try(var.m["b"], 80, 70000)` | Warning: 70000 can reach the argument | Only the first argument of `try` was asked whether it can fail, but 80 always wins | Unnoticed mutations, later `TestTerraformCrosscheck` by itself | `TestReachableValues` |
| `local.all["*"].port` behind a condition | Warning: the value of another entry can reach the argument | `*` was also the internal mark for any key | Unnoticed mutations | `TestReachableValues` |
| `lookup(local.sizes, var.env, {}).label` where the validation of `env` permits only existing keys | Warning: this fails whenever the key is missing. True, but the key is never missing | The validation was not considered | Unnoticed mutations | `TestFindingsThatTerraformConfirms` |
| `is_read_only` and `restricted_roles` together in `datadog_dashboard` 4.35.0 | Error: the two arguments exclude each other | The provider keeps the code of the resource that it replaced, and the limits were read from there. Only code that the registered function leads to counts now | `scripts/oracle.sh` on more providers | `TestRegisteredImplementation` |
| `public_key = file("~/.ssh/id_rsa.pub")` | Error: error in function call | `~` was looked up as a directory in the module. Terraform expands it to the home directory, which tfck does not read | The examples in the documentation of providers | `TestFiles` |
| `account_kind = "BlobStorage"` in `azurerm_storage_account` 5.16.0 | Error: not a permitted value | Until its next major version the provider replaces this argument by one that permits more, after the schema that was read | The examples in the documentation of providers | `TestReplacedArguments` |
| `api_provider = "AWS_API_GATEWAY"` in `snowflake_api_integration_amazon_api_gateway` | Error: not a permitted value | The schema of this resource is assembled in a way that is not read, and a similar one in a variable of another resource was taken instead. Variables count now only if the registered function leads to them | `scripts/oracle.sh` on more providers | `TestRegisteredVariables` |
| `output "all" { value = azapi_resource.a }` with Azure/azapi 2.14.0 | Error: the output needs `sensitive = true` | Write-only arguments are hidden in reports, and were taken for sensitive ones in references as well. They are null there | Azure's own modules | `TestMarkSensitive` |
| An assertion on an argument in `ignore_changes`, after an earlier run of the same test file applied another value | Error: the assertion fails | The value of the state was not considered | Azure's own modules | `TestLanguageTestFiles` |
| `file("tests/data.txt")` in an assertion of a run with `module { source = "./ex" }` | Error: error in function call | The path was resolved in the other module | Azure's own modules | `TestLanguageTestFiles` |
| `on_failure = halt` in the `action_trigger` of a resource with unknown instances | Error: `halt` is no reference | One of two checks did not know that the word is a keyword | Azure's own modules | `TestNewerLanguage` |
| `terraform_data.b[0]` with `count = 0`, inside a resource whose `for_each` is unknown | Error: invalid index | The instance may only exist together with the element | Azure's own modules | `TestInstancesIfCreated` |
| `for_each = var.on && false ? toset(var.names) : []` | Error: expected a map or a set. Introduced by the fix for `count = local.unknown && false ? 1 : 0` below, and found a few hours later | Only the arm that is taken was evaluated, so `[]` did not become a set | Examples with their modules installed | `TestInstancesIfCreated` |
| `zone_id = var.zone`, which is "" by default, in a resource whose `count` is unknown | Error: at least 1 character. Now a warning | It matters only if the resource is created | Examples with their modules installed | `TestNullInUncertainInstance` |
| `variables.tf` as a symbolic link to `../shared/variables.tf` | Errors: undeclared references | Links were left out when the files of a directory were listed | Modules for AWS and Google | `TestLinkedFiles` |
| A module with `configuration_aliases = [aws.other]` that also has `provider "aws" { alias = "other" }` | Error: the call must pass the configuration | Only what the call passes was considered | Modules for AWS and Google | `TestProviderAliases` |
| `count = local.unknown && false ? 1 : 0` with a wrong index inside | Error: invalid index | The condition was taken for open although one operand decides it | Modules for AWS and Google | `TestInstancesIfCreated` |
| A required argument that is null through an omitted input, in a resource whose `count` is unknown | Error: required argument is missing. Now a warning | It matters only if the resource is created | Modules for AWS and Google | `TestNullInUncertainInstance` |
| `coalesce(toset(["a"]), tolist([1]))` | Error: error in function call | Terraform skips an argument that does not convert to the common type | Random calls compared with Terraform | `TestCoalesceMixedCollections` |
| `fileset(path.module, "**[")` | Error: error in function call | Terraform notices a mistake in a pattern only when a file name is compared with that part | Random calls compared with Terraform | `TestFilesetPatterns` |
| `fileset(path.module, "templates/*.yaml")[...]` where `templates` is a symbolic link to a directory | Error: invalid index | Links were not followed, and the result was taken for complete | Planning public examples with mistakes | `TestFilesetLinkedDirectories` |

## How to look for more

- `go test ./internal/crosscheck` compares generated configurations with an equivalent form and with Terraform. A workflow runs it for longer on each push to main, from another seed. If it cannot produce a kind of code, it cannot find its bugs: the `dynamic` blocks above were missing from its generator. So extend the generator with each fix.
- Compare the findings before and after a change on many public modules. A change to `coalesce` once passed all tests and added about a thousand false errors there; it was corrected before it was merged.
- Look at each error in modules that their publisher tests, and that `terraform validate` accepts. About 350 repositories for Azure, AWS and Google showed eleven of the rows above. Most of the other errors were mistakes that appear only in a plan.
- Run the examples in the documentation of providers, and ask `terraform validate` about each that gets an error. About 10,000 examples for AWS, Azure and Google showed two of the rows above.
- `scripts/oracle.sh` also compares each list of permitted values with the one in the provider's message, since a list that is too short rejects valid values.
- Check a doubtful finding with `terraform validate`, or `terraform plan` on a copy that needs no credentials. Mock providers in `terraform test` do not replace those that a module uses or configures by itself, so leave no credentials and no network within reach. Do not trust a claim about Terraform without running it.
