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

## Expanded public corpus

tfck analyzed 876 roots from shallow checkouts, including examples and submodules, without running upstream scripts or Terraform. At least three repositories exercised each of JSON configuration, heavy dynamic expansion, `moved`, `import`, `check`, and `ephemeral`. Each matrix ran 3,504 offline and 2,808 RPC diagnoses in both modes and profiles. RPC reused connections to the supplied `aws` 6.75.0 and `google` 8.12.0 providers, selected by resource prefix rather than the modules’ provider pins. The table sums error records across variants, comparing `15f2f7a` with the trial fixes; the two import tutorial URLs resolve to the same revision. The 24 separate runs against the three pinned roots are excluded from the table; all 12 symbolic runs found zero errors. No crash, `TFCK_EVAL`, or run over 10 seconds was observed in the matrices or the 116-run cold RPC sample.

| Repository | Revision | Roots | Symbolic errors | Concrete errors |
| --- | --- | ---: | ---: | ---: |
| [terraform-azurerm-avm-res-compute-virtualmachine](https://github.com/Azure/terraform-azurerm-avm-res-compute-virtualmachine) | `6dda98f7b0f7dd00fd04b67f4b088ef4fdecca98` | 31 | 22 → 0 | 60 → 56 |
| [terraform-azurerm-avm-res-keyvault-vault](https://github.com/Azure/terraform-azurerm-avm-res-keyvault-vault) | `a1ace54103f99467d7ff74ededfa58e0105c4fa5` | 9 | 8 → 0 | 26 → 22 |
| [terraform-azurerm-avm-res-network-applicationgateway](https://github.com/Azure/terraform-azurerm-avm-res-network-applicationgateway) | `3a8a8dcdff4134c7da4e91f285b4cc8b25fac16b` | 18 | 2 → 0 | 8 → 6 |
| [terraform-azurerm-avm-res-network-virtualnetwork](https://github.com/Azure/terraform-azurerm-avm-res-network-virtualnetwork) | `27d44f7edbac1cb49a1c15527707b27f68dc20b8` | 23 | 8 → 0 | 34 → 30 |
| [terraform-azurerm-avm-res-resources-resourcegroup](https://github.com/Azure/terraform-azurerm-avm-res-resources-resourcegroup) | `deda3ab06d259630d7cbc07603a43044aa30ab98` | 5 | 0 → 0 | 4 → 4 |
| [terraform-azurerm-avm-res-storage-storageaccount](https://github.com/Azure/terraform-azurerm-avm-res-storage-storageaccount) | `23136c716dd6f9aa57d9e82c923fbc358e1a106e` | 37 | 34 → 0 | 110 → 100 |
| [cloudposse/terraform-aws-ecs-alb-service-task](https://github.com/cloudposse/terraform-aws-ecs-alb-service-task) | `3257ea5cc24eb4f39a3c134828951530b2c3e225` | 3 | 0 → 0 | 198 → 198 |
| [cloudposse/terraform-aws-eks-cluster](https://github.com/cloudposse/terraform-aws-eks-cluster) | `7b9902e30a559f26daa03b8fe4bdbe6ca9bde6bb` | 3 | 16 → 12 | 72 → 68 |
| [cloudposse/terraform-aws-iam-role](https://github.com/cloudposse/terraform-aws-iam-role) | `1033fc3dad3196ecbee53f426cd8fc916a615721` | 2 | 0 → 0 | 16 → 16 |
| [cloudposse/terraform-aws-rds](https://github.com/cloudposse/terraform-aws-rds) | `0ea40fa3592093c588fffec1cada3ada9b99bce9` | 3 | 8 → 8 | 186 → 186 |
| [cloudposse/terraform-aws-vpc](https://github.com/cloudposse/terraform-aws-vpc) | `3c57536250b0d2d7db1351662a457a1d4ab2a21d` | 5 | 0 → 0 | 44 → 44 |
| [terraform-google-examples](https://github.com/GoogleCloudPlatform/terraform-google-examples) | `3cbbf77898de2b723eaa5fb1837e7b68a70cc44e` | 7 | 90 → 80 | 114 → 104 |
| [learn-terraform-checks](https://github.com/hashicorp-education/learn-terraform-checks) | `f529228bc6dd958b9fcd2518e7d305c60997e64d` | 1 | 4 → 4 | 4 → 4 |
| [learn-terraform-import](https://github.com/hashicorp-education/learn-terraform-import) | `7c3edec5ab8a84858e4a26ffe5e18e2047a09441` | 1 | 0 → 0 | 0 → 0 |
| [learn-terraform-import (redirect)](https://github.com/hashicorp/learn-terraform-import) | `7c3edec5ab8a84858e4a26ffe5e18e2047a09441` | 1 | 0 → 0 | 0 → 0 |
| [learn-terraform-move](https://github.com/hashicorp/learn-terraform-move) | `05e69299719236c870756f7a80d859c6a4f8c4cb` | 2 | 0 → 0 | 4 → 4 |
| [terraform](https://github.com/hashicorp/terraform) | `ff79b3b490ca06ec4acc0003212f46a0e89c9008` | 13 | 26 → 20 | 28 → 22 |
| [terraform-cdk](https://github.com/hashicorp/terraform-cdk) | `a0c56138e2b4c7b6c128bd7ba08a8e317df852af` | 25 | 32 → 32 | 46 → 46 |
| [terraform-guides](https://github.com/hashicorp/terraform-guides) | `081835f17429b7bb9e39a8ca29c68eb0fecd8ce1` | 47 | 662 → 614 | 724 → 676 |
| [terraform-aws-alb](https://github.com/terraform-aws-modules/terraform-aws-alb) | `6c6e48c10d450d01cf6715346e926df0b858efc2` | 7 | 8 → 8 | 16 → 16 |
| [terraform-aws-autoscaling](https://github.com/terraform-aws-modules/terraform-aws-autoscaling) | `6d1bd51670bbc10310a33273aee1fe329da0645b` | 3 | 2 → 0 | 10 → 8 |
| [terraform-aws-cloudfront](https://github.com/terraform-aws-modules/terraform-aws-cloudfront) | `08d61f52ba35837e42f8e4d7e2333c5bca859f9e` | 6 | 16 → 16 | 26 → 26 |
| [terraform-aws-ec2-instance](https://github.com/terraform-aws-modules/terraform-aws-ec2-instance) | `4dfedcdd1f26006009c52439bbadba40a76ddb79` | 4 | 0 → 0 | 0 → 0 |
| [terraform-aws-ecs](https://github.com/terraform-aws-modules/terraform-aws-ecs) | `19e7a5dec5a2f5d052c7896654c9fd512e4ea0c8` | 16 | 0 → 0 | 28 → 28 |
| [terraform-aws-eks](https://github.com/terraform-aws-modules/terraform-aws-eks) | `f057d60777dce405957db9afe9a22cac1783a365` | 19 | 12 → 10 | 108 → 108 |
| [terraform-aws-iam](https://github.com/terraform-aws-modules/terraform-aws-iam) | `f8a3d656c0922572bfb6efa4a6e2cc6193c01f4b` | 24 | 0 → 0 | 18 → 18 |
| [terraform-aws-lambda](https://github.com/terraform-aws-modules/terraform-aws-lambda) | `a3aef1392880f02f6b52bbd553c4d12f565541db` | 25 | 20 → 20 | 32 → 32 |
| [terraform-aws-rds](https://github.com/terraform-aws-modules/terraform-aws-rds) | `175da043429cbbe41c512f976105719f6d0e538c` | 26 | 6 → 0 | 34 → 32 |
| [terraform-aws-route53](https://github.com/terraform-aws-modules/terraform-aws-route53) | `883f987d6bb328c09bd4dfc5a04024534b371d59` | 10 | 0 → 0 | 6 → 6 |
| [terraform-aws-s3-bucket](https://github.com/terraform-aws-modules/terraform-aws-s3-bucket) | `65413ddedcd584e8e7601bc72792a827ec773c23` | 26 | 48 → 48 | 74 → 74 |
| [terraform-aws-secrets-manager](https://github.com/terraform-aws-modules/terraform-aws-secrets-manager) | `f3d3da1c801816563080065c5f37f212c8dee444` | 3 | 8 → 0 | 4 → 0 |
| [terraform-aws-security-group](https://github.com/terraform-aws-modules/terraform-aws-security-group) | `b3c1b2e8beff9671960f874f5569d77c803b0127` | 110 | 0 → 0 | 0 → 0 |
| [terraform-aws-vpc](https://github.com/terraform-aws-modules/terraform-aws-vpc) | `de96717ffa9ef9315ea14687055c0d53f85db5c6` | 19 | 0 → 0 | 16 → 16 |
| [terraform-google-cloud-storage](https://github.com/terraform-google-modules/terraform-google-cloud-storage) | `c7effc0be0f4de78ae45d8d9d426f8478cc397ca` | 5 | 0 → 0 | 40 → 40 |
| [terraform-google-iam](https://github.com/terraform-google-modules/terraform-google-iam) | `9b9eacfa2b4f849b5ef183cf5124b1e72aa72363` | 56 | 0 → 0 | 658 → 658 |
| [terraform-google-kubernetes-engine](https://github.com/terraform-google-modules/terraform-google-kubernetes-engine) | `22bcab5eba6e92cc4f0cec135e1572e7e5a08df5` | 105 | 64 → 46 | 1710 → 1668 |
| [terraform-google-lb-http](https://github.com/terraform-google-modules/terraform-google-lb-http) | `aa5991c527901391e690bae9b5edecec71930f4b` | 33 | 20 → 20 | 212 → 212 |
| [terraform-google-network](https://github.com/terraform-google-modules/terraform-google-network) | `42394da38ac040c7486308a76f5cbdc5491b5780` | 68 | 20 → 16 | 538 → 534 |
| [terraform-google-project-factory](https://github.com/terraform-google-modules/terraform-google-project-factory) | `eeda8a6ece829ceab899fbb528279bb4cff52ff7` | 33 | 0 → 0 | 400 → 400 |
| [terraform-google-service-accounts](https://github.com/terraform-google-modules/terraform-google-service-accounts) | `570caafff32d2cdbaee61069c2d209d6bfc9968e` | 12 | 0 → 0 | 80 → 80 |
| [terraform-google-sql-db](https://github.com/terraform-google-modules/terraform-google-sql-db) | `f91231862cea1a89a8fc342166a47b35f969e469` | 30 | 4 → 4 | 220 → 220 |
| **Total** | | **876** | **1,140 → 958** | **5,908 → 5,762** |

### Remaining cases

Symbolic errors after the fixes, in descending frequency:

| Code | Records | Source review and remaining limits |
| --- | ---: | --- |
| `TFCK_EXPRESSION` | 632 | Mostly pre-0.12 syntax, legacy remote-state references, incomplete fixtures, or `file()` on binary ZIP files. One conditional over complementary instance counts still reports a false type mismatch. |
| `TFCK_CYCLE` | 136 | Coarse module dependencies: tfck can treat an independent output as depending on a separate input. |
| `TFCK-V001` | 82 | Arguments absent in the attached schema, including legacy arguments and beta-provider fields checked against the stable schema. |
| `TFCK-V006` | 76 | Legacy block forms and schema mismatches. SDK block handling already fixes the three modern security-group sites; legacy `tags` blocks still do not match a map attribute. |
| `TFCK-V010` | 12 | The attached provider requires arguments omitted by mock-provider import fixtures. |
| `TFCK_DUPLICATE_KEY` | 12 | Real duplicate keys promoted to errors by the strict profile. |
| `TFCK_REFERENCE` | 8 | Module references whose declaration is absent in the example snapshot. |

Minimal reproductions of the deferred false positives:

- **Module feedback:** Set `feedback = module.child.independent` on a module call. In the child, declare `feedback` as a number and export outputs `independent = 1` and `used = var.feedback`. tfck reports a cycle; Terraform validates the configuration because `independent` does not depend on `feedback`.
- **Complementary instances:** Give two local modules counts `var.pick ? 1 : 0` and `var.pick ? 0 : 1` and output `value` as `{x = 1}` and `{y = [true]}`, respectively. `var.pick ? module.left[0].value : module.right[0].value` validates in Terraform but triggers a type mismatch in tfck.
- **Provider selection:** Declare `google-beta` as required and configure a `google_compute_global_forwarding_rule` with `name = "fixture"`, `target = "all-apis"`, `provider = google-beta`, and `allow_psc_global_access = true`. Attaching only the stable executable produces `TFCK-V001` on the last argument; offline analysis reports no error. The beta executable was not available.

Remaining diagnostics whose severity is `deferred`, ordered by total frequency across both modes:

| Code | Symbolic | Concrete | Reason |
| --- | ---: | ---: | --- |
| `TFCK_SCHEMA` | 8,394 | 5,742 | No schema for the resource type. |
| `TFCK_MODULE` | 5,578 | 5,134 | The module source is not available inside the analysis root. |
| `TFCK_DYNAMIC` | 7,302 | 252 | Dynamic block cardinality is unknown. |
| `TFCK_SCOPE` | 2,060 | 1,994 | The runtime block, provider function, or scoped data validation is not implemented. |
| `TFCK_CONDITION` | 2,282 | 164 | An assertion or condition needs a value not available statically. |
| `TFCK_KEYS` | 1,128 | 296 | Instance keys or their plan-knownness could not be established. |
| `TFCK_COUNT` | 794 | 228 | An instance count could not be established or bounded. |
| `TFCK-V008` | 424 | 68 | A provider check needs a value not available statically. |
