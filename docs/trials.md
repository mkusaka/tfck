# Public module trials

Two kinds of runs check tfck against public code. The pinned trial runs in CI and guards three modules against changes in their diagnostics. The survey looks for false alarms in a wide range of repositories and is repeated by hand. No upstream files are included in this repository.

## Survey

The latest survey covered 146 public repositories with AWS, Google Cloud, Azure and other providers, including examples, submodules and test fixtures. Schemas came from the cache for AWS 6.75.0, Google 8.12.0 and Azure 5.16.0. Roots with an error outside test and documentation directories were initialized and checked again with `terraform validate` 1.15.0. Where the two disagreed, the source or a minimal copy under `terraform plan` decided.

- **False alarms.** Six patterns were found and fixed, among them `resource.TYPE.NAME`, `lookup` in an object with a default of another type, sensitive marks that spread through `lookup`, and `fileset` with a leading slash. They are now [regression tests](../internal/analysis/module_survey_test.go).
- **Errors that `terraform validate` accepts and a plan would hit**, once the optional input behind them is used. Typical causes are an attribute missing from the declared object type, `each.value` without `for_each`, an iterator read without `.value`, and a list where a map is required.
- **Expected errors.** Modules written for an older major version of a provider fail against the newer schema, and fixtures that are not complete roots have undeclared references.
- Terraform's own test configurations: none that Terraform accepts is rejected by tfck.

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

To run offline, pass `--sources DIR` pointing to a directory of snapshots named after the upstream repositories. The recorded run used this option with files obtained from the pinned GitHub revisions. The script enumerates main, outputs, variables and versions files, the VPC flow logs file, and the five Google child module directories. It excludes examples and tests. The private service access child has no outputs file.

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
