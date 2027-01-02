# Public module trials

Two kinds of runs check tfck against public code. The pinned trial runs in the release workflow and guards three modules against changes in their diagnostics. The survey looks for false alarms in a wide range of repositories and is repeated by hand. No upstream files are included in this repository.

## Survey

The latest survey covered 146 public repositories with AWS, Google Cloud, Azure and other providers, including examples, submodules and test fixtures. Schemas came from the cache for AWS 6.75.0, Google 8.12.0 and Azure 5.16.0. Roots with an error outside test and documentation directories were initialized and checked again with `terraform validate` 1.15.0. Where the two disagreed, the source or a minimal copy under `terraform plan` decided.

- **False alarms.** Six patterns were found and fixed. They are in the [list of false alarms](false-alarms.md).
- **Errors that `terraform validate` accepts and a plan would hit**, once the optional input behind them is used. Typical causes are an attribute missing from the declared object type, `each.value` without `for_each`, an iterator read without `.value`, and a list where a map is required.
- **Expected errors.** Modules written for an older major version of a provider fail against the newer schema, and fixtures that are not complete roots have undeclared references.
- Terraform's own test configurations: none that Terraform accepts is rejected by tfck.

## Injected mistakes

`scripts/mistakes.py` puts one mistake at a time into modules that Terraform and tfck both accept: a misspelled name of an argument, block, attribute, input or function, a value in a list or a list as a value, a missing line, or other text. It then compares the errors of `terraform validate` 1.17.3, with initialized providers, and of tfck: the place, and for the most frequent errors also the code. Nothing is planned.

```sh
python3 scripts/mistakes.py terraform ./tfck 400 1 path/to/module path/to/another
```

With 1,800 mistakes in up to 95 modules for AWS, Google Cloud and Azure, Terraform reported 1,357 and tfck all of these. tfck reported 153 more, most of them in `dynamic` blocks, in `for` expressions over inputs and in data sources, which Terraform evaluates only with values. The rest are valid, such as an optional argument less, or show only in a plan. CI repeats 300 mistakes with other seeds for each push to main, and fails if tfck misses more than two errors. Three modules left out had errors of their own: one from upstream that `validate` accepts and a plan rejects, the other two from fixtures whose files had not been copied.

### Mistakes that only a plan finds

The same mistakes were put into 33 examples of public AWS and Google Cloud modules, which set realistic inputs and call the module in their repository. `terraform test` with mock providers then planned each without credentials. In concrete mode, of 393 mistakes that fail `validate` or the plan, tfck reports 388 as errors and 2 as warnings. It misses 3: two values in the rules of a default network ACL, which it reads now, and `element` on an empty list in a resource whose count depends on a data source. All 18 errors of tfck in examples that still could be planned point to the mistake, in code that the plan did not evaluate.

A second run changed values instead of names: empty and null values, numbers out of range, other types, duplicate and missing entries, and values that are only known after apply. It used 330 public examples that can be planned with mock providers, without credentials or a network. Of 653 changes that made the plan fail, tfck reports 606 as errors and 33 as warnings, most of the latter for values that are only known after apply and reach a `count` or `for_each`. It says nothing about 14, each for another reason.

### Failing plans

63 public modules for AWS and Google Cloud without module calls were planned with placeholder inputs, mock credentials and no network. `terraform validate` rejects three, and 25 more fail only when they are planned. In concrete mode tfck finds 22 of these 25 before, and the three others too. It misses one failure that comes from the missing network and two from checks of the Google provider. Of the 35 modules that can be planned, tfck reports no error in the root.

## Limits for each push

`scripts/mistakes.sh` also runs `scripts/unchecked.py` on its six modules with their providers, and CI shows the table for each push to main. Three numbers must not exceed `scripts/unchecked.json`:

- **Errors** in these valid modules are false alarms. The limit is 0.
- **Deferred findings** admit that something was not checked. Lower the limit after an improvement.
- **Resources without instances** in any analysis are checked only in shape. If tfck is wrong about `count` or `for_each`, a mistake in their body goes unnoticed. This happened with `fileset(path.module, "../scripts/*.ps1")`, which was taken for empty.

An improvement can raise the number of deferred findings: the corrected `fileset` made eight parts visible that had been skipped. So look at all three.

## Pinned trial

Build the CLI from the repository root and run the following commands. Python fetches only the listed files over HTTPS from the pinned revisions. The analyzer runs locally on each copy.

```sh
go build -trimpath -o tfck ./cmd/tfck
python3 scripts/trials.py --binary ./tfck
python3 scripts/trials.py --binary ./tfck --mode concrete --details
python3 scripts/trials.py --binary ./tfck --profile strict --details
python3 scripts/trials.py --binary ./tfck --profile strict --mode concrete
python3 scripts/trials.py --binary ./tfck --mutate
```

To run offline, pass `--sources DIR` pointing to a directory of snapshots named after the upstream repositories. The script enumerates main, outputs, variables and versions files, the VPC flow logs file, and the five Google child module directories. It excludes examples and tests. The private service access child has no outputs file.

## What remains unchecked with providers

Repeat `--provider-bin NAME=FILE` for trusted local executables. `aws` runs on both AWS modules. `google` and `google-beta` can run together on the network module, each pinned to its provider address. Omit a binary to skip RPC for that provider. For example:

```sh
python3 scripts/trials.py --binary ./tfck --sources "$TFCK_SOURCES" \
  --provider-bin "aws=$TFCK_AWS_PROVIDER" --provider-bin "google=$TFCK_GOOGLE_PROVIDER"
```

The trial counts findings with severity `deferred`, by project and code, excluding warnings and seeded errors. `not run` means no executable was supplied; a partial RPC total covers only the projects marked as run. In compatible symbolic mode, the run with stable providers found:

| Project | Without provider | With provider |
| --- | ---: | ---: |
| AWS VPC | 84 | 0 |
| AWS security group | 7 | 2 |
| Google network | 9 | 2 |
| **Total** | **100** | **4** |

Without providers, 97 of the 100 findings are missing schemas. With them, three input-dependent conditions and one resource that needs `google-beta` remain deferred. To attach the beta provider add `--provider-bin "google-beta=$TFCK_GOOGLE_BETA_PROVIDER"` with a separate executable. Only the runner's argument forwarding was tested for beta. All three modules reported zero errors in both symbolic profiles with and without the stable providers. Any error in an unmodified symbolic run fails the trial.

### Regression check

Run `python3 scripts/trials.py --verify --measure --binary ./tfck`. Each upstream file is fetched once per run. For offline verification add `--sources` with a directory containing the three named project trees. The source check hashes the concatenation of the binary SHA-256 digests in the order returned by `sources`. The checked-in [snapshot](../scripts/trials.json) stores only digests and diagnostic counts.

For each project the release workflow checks both profiles in both modes, repeats provider-free compatible symbolic diagnosis in 30 cold processes with identical output, and injects an undeclared variable and invalid set element type. Review diagnostic changes at their source positions with `--details` before updating the counts. Counts alone cannot distinguish two findings with the same code. After review, rerun with `--update` instead of `--verify` to refresh the provider-free counts for all four profile/mode combinations. The source digests must match, and RPC counts are not stored.
