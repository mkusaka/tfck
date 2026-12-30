# Public module trials

The P5 trial runs `tfck diagnose` against selected native HCL files from three pinned public repositories. No Terraform initialization, state, provider binaries, schema downloads or credentials are used. The script stages source files in temporary directories. No upstream files are included in this repository.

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
- Each temporary root was also tested with an undeclared variable reference and a numeric set used as a resource's `for_each`. All six seeded errors were detected at their source lines. This small trial does not estimate recall for provider rules, conditional branches or arbitrary modules.

## Reproduction

Build the CLI from the repository root and run the following commands. Python fetches only the listed files over HTTPS from the pinned revisions. The analyzer runs locally on each copy.

```sh
go build -o tfck ./cmd/tfck
python3 scripts/trials.py --binary ./tfck
python3 scripts/trials.py --binary ./tfck --mode concrete --details
python3 scripts/trials.py --binary ./tfck --mutate
```

To run offline, pass `--sources DIR` pointing to a directory of snapshots named after the upstream repositories. The recorded run used this option with files obtained from the pinned GitHub revisions. The script enumerates main, outputs, variables and versions files, the VPC flow logs file, and the five Google child module directories. It excludes examples and tests. The private service access child has no outputs file.

The next coverage priority is cached provider schemas for these modules. They account for the largest category of deferred checks.
