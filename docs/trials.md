# Public module trials

The P5 trial runs `tfck diagnose` against selected native HCL files from three pinned public repositories. The baseline needs no Terraform initialization, state, provider binaries, schema downloads or credentials. An optional second run uses trusted local provider executables. The script stages source files in temporary directories. No upstream files are included in this repository.

## Observations

The compatibility profile produced the following results. Counts describe this snapshot and can change as diagnostics improve.

| Project at tested revision | Files | Bytes | Symbolic errors | Symbolic deferred | Concrete errors | Concrete deferred |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| [terraform-aws-vpc](https://github.com/terraform-aws-modules/terraform-aws-vpc/tree/de96717ffa9ef9315ea14687055c0d53f85db5c6) | 5 | 146735 | 0 | 175 | 0 | 4 |
| [terraform-aws-security-group](https://github.com/terraform-aws-modules/terraform-aws-security-group/tree/b3c1b2e8beff9671960f874f5569d77c803b0127) | 4 | 9919 | 0 | 13 | 0 | 2 |
| [terraform-google-network](https://github.com/terraform-google-modules/terraform-google-network/tree/42394da38ac040c7486308a76f5cbdc5491b5780) | 23 | 52925 | 0 | 23 | 3 | 6 |

- The VPC sample exercises 239 input declarations and 84 resource or data blocks. The security group sample adds optional object fields and repeated resources. The network sample includes five local child modules.
- Symbolic analysis deferred 97 checks for unavailable schemas, 86 for instance counts, 16 for dynamic blocks, nine for instance keys and three for conditions. Input defaults reduce the total from 211 to 12 deferred checks in concrete mode. This comparison exposes how much depends on assumptions about root inputs.
- The three concrete errors correspond to required inputs `project_id`, `network_name` and `subnets` in the network root. The declarations at lines 17, 22 and 45 of its variables file have no defaults. No false positive was observed among the reported errors. The absence of errors in symbolic mode does not establish that every expression is valid.
- Each temporary root was also tested with an undeclared variable reference and a numeric set used as a resource's `for_each`. All six seeded errors were detected at their source lines with codes `TFCK_REFERENCE` and `TFCK_EACH`. This small trial does not estimate recall for provider rules, conditional branches or arbitrary modules.

## Nullability and fallback review

Strict symbolic analysis reported 43 warnings. Of these, 42 were `TFCK_NULL_USE` (28 in VPC, six in security group and eight in network). The remaining `TFCK_NULL_META` concerned `for_each = var.customer_gateways` in VPC. Its default is an empty map, and the declaration permits callers to pass null. No `TFCK_OPTIONAL_DEFAULT` warnings occurred. The warnings concern direct inputs used as conditions, collections and object parents where a caller can explicitly supply null. Multiple expressions may depend on one input. The count measures diagnostic sites. Some share the same underlying cause. Neither compatible mode nor strict concrete mode emitted fallback or nullability warnings on the tested snapshots.

An initial rule also warned about nullable `each.value` in comprehensions returning merged objects. In the network firewall module, successful calls to `merge` already guarantee an object. Restricting speculative null warnings to direct variable uses reduced the strict symbolic count from 101 to 42. Concrete mode also initially flagged a known false boolean inside a default object and guarded branches selected by overridable defaults. We removed these inferences from concrete-mode advice.

Synthetic tests cover lazy fallback behavior and branch-local facts, including negative examples with nullable objects and missing map keys. The public samples did not independently exercise every fallback rule. The remaining possible null uses have not been verified against every caller or execution path.

## Reproduction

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

Pass `--provider-bin NAME=FILE` for each trusted local executable. The AWS binary runs on both AWS modules; the Google binary runs on the network module. Omit either option to skip RPC for that provider. For example:

```sh
python3 scripts/trials.py --binary ./tfck --sources "$TFCK_SOURCES" \
  --provider-bin "aws=$TFCK_AWS_PROVIDER" --provider-bin "google=$TFCK_GOOGLE_PROVIDER"
```

The table counts findings with severity `deferred`, by project and code, before and after attaching the provider. It excludes warnings and seeded errors. `not run` means no executable was supplied; a partial RPC total covers only the projects marked as run. These are counts of unchecked sites, not percentages of Terraform covered. In compatible symbolic mode, attaching both providers reduced the counts from 175 to 92 for VPC, 13 to 8 for security group and 23 to 18 for network (211 to 118 overall). No `TFCK_SCHEMA` deferrals remained, but four provider constraints still depended on unknown values (`TFCK-V008`). All three modules reported zero symbolic errors with and without providers. Any error in an unmodified symbolic run fails the trial.

## Repeated cold process checks

Run `python3 scripts/trials.py --binary ./tfck --measure` to compare 30 additional cold CLI processes per snapshot with a reference invocation. The script checks exact stdout and status equality, including diagnostic ordering and IDs. Source retrieval is outside the timed region. A shared Linux amd64 development worker using Go 1.27.5 produced these nearest-rank p95 times in symbolic compatible mode.

| Snapshot | CLI p95 | Identical reports |
| --- | ---: | ---: |
| AWS VPC | 891.6 ms | 30/30 |
| AWS security group | 299.1 ms | 30/30 |
| Google network | 377.2 ms | 30/30 |

These timings include startup and local I/O. They exclude provider RPC and are sensitive to concurrent work. They are not cross-machine performance guarantees.

## Candidate regression check

Run `python3 scripts/trials.py --verify --measure --binary ./tfck`. Each upstream file is fetched once per run. For offline verification add `--sources` with a directory containing the three named project trees. The source check hashes the concatenation of the binary SHA-256 digests in the order returned by `sources`. The checked-in [snapshot](../scripts/trials.json) stores only digests and diagnostic counts.

For each project the release workflow checks both profiles in both modes, repeats provider-free compatible symbolic diagnosis in 30 cold processes with identical output, and injects an undeclared variable and invalid set element type. Review diagnostic changes at their source positions with `--details` before updating the counts. Counts alone cannot distinguish two findings with the same code. After review, rerun with `--update` instead of `--verify` to refresh the provider-free counts for all four profile/mode combinations. The source digests must match, and RPC counts are not stored.
