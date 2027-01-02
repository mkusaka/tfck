---
name: tfck
description: Check, search and refactor Terraform configuration without state, credentials or a plan, using the tfck command. Use after writing or editing .tf files and before terraform validate or plan, to find where a resource argument, variable or module is used, to see the type or the allowed arguments of something, to rename, move or delete Terraform code with all references, to see what a pull request breaks, or when a task mentions tfck or a code such as TFCK_REFERENCE or TFCK-V001.
---

# tfck

tfck reads Terraform configuration and reports what would fail in validate, plan or apply. It needs no state and no cloud credentials, and it does not start Terraform. Without a schema cache it skips the checks of provider arguments.

`tfck version` must work. If not, follow "Start" in https://github.com/mkusaka/tfck. This text belongs to the version that printed it: `tfck skill` prints the one for yours.

## After every edit

```sh
tfck modules/app              # a directory with all below it, and the root modules that call it
tfck main.tf:12:9             # one declaration: docs, type, references and findings
```

Exit status 0 means no errors, but there can be warnings and deferred checks: read them. 1 means errors, 2 that the command failed or nothing matched, and 3, only with `--require-complete`, that some check is missing. An `error` fails for certain or as soon as the code is used. A `warning` can fail for some inputs or has no effect. `deferred` is a check that could not be performed, not a problem in the code. Before you call the work done, run with `--require-complete`, and name what stays unchecked.

If it reports `TFCK_SCHEMA`, the schemas are missing. `tfck init DIR` downloads modules into `.terraform/tfck`, reads no state, fills the cache, and can add to `.terraform.lock.hcl`. It needs no `terraform` command. It needs the network and runs the providers, so ask first if the repository is not trusted. `tfck init DIR --provider-source` also downloads the source of the providers once, and from then on tfck knows limits such as "at most 900" and which changes replace a resource. Without it, check such limits yourself.

## Repair findings

```sh
tfck docs TFCK_VALUE          # what a code means and when it is reported
tfck --fix --dry-run          # verified repairs as a diff
tfck --fix                    # apply them
tfck --format json            # exact ranges, and the edits of a repair in "fix"
```

Read `cases` for the inputs, files or omitted defaults named in a finding, and `more_cases` for the number not shown.

Use the repair of tfck if there is one: a second analysis of its module and its callers found no new error. Run `tfck` again after it, since a repair can reveal a problem that depends on an input. `"safety": "unsafe"` marks a change that needs `--unsafe` and your judgement. `fix_skipped` says why a repair was refused, such as an error that it would cause in a caller. Repair what is left by hand, and run `tfck` again: a repair can reveal the next problem. Do not hide a finding to get a clean result. If it is wrong or intended, put `# tfck:ignore CODE reason` above the line and tell the user.

## Find code

Prefer this to grep: it knows blocks, references and callers.

```sh
tfck -p 'instance_type = $TYPE'               # $X is one node, $$$ any number, as in ast-grep
tfck -k 'aws_instance[instance_type="t3.micro"]'
tfck -k 'variable#size'                       # with its type, default, docs and references
tfck -k ':unused'                             # what nothing uses
tfck --complete 'resource "aws_sqs_queue" "q" { '   # its arguments, with values, limits and defaults
tfck type 'local.subnets' --root DIR          # the type of an expression
```

## Change code

Each action takes the same selection and updates references and callers in the repository. Add `--dry-run` first.

```sh
tfck -k 'variable#size' --rename instance_size       # also adds moved blocks for resources
tfck -k 'variable#old' --delete                      # refuses while something refers to it
tfck -p 'lookup($M, $K)' -r '$M[$K]'                 # rewrite each match
tfck modules/net --move modules/network              # updates the paths that lead there
```

## Review a change

```sh
tfck affected --base origin/main    # root modules that the changes reach
tfck ROOT --base origin/main        # renames without moved blocks, and changes that break callers
```

## More

- `tfck docs` lists the documentation, `tfck docs ID` prints a section, and `tfck docs search "ignore a finding"` searches it. All of it works offline.
- Quote patterns with single quotes, because the shell expands `$`.
- Values of inputs stay unknown on purpose. Add `--var-file FILE` to check one environment.
