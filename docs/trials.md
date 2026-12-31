# Public module trials

The trial runs `tfck diagnose` against selected native HCL files from three pinned public repositories. The baseline needs no Terraform initialization, state, provider binaries, schema downloads or credentials. An optional second run uses trusted local provider executables. The script stages source files in temporary directories. No upstream files are included in this repository.

## Observations

The compatibility profile produced the following results at commit 59139b4, before unknown expansions were analyzed through representatives. They are kept as the baseline. [What remains unchecked](#what-remains-unchecked-with-providers) has the current counts.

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

Before length and element inference these totals were 104 and 13. Without providers, 97 of the 100 findings are missing schemas. With them, three input-dependent conditions and one resource that needs `google-beta` remain deferred. To attach the beta provider add `--provider-bin "google-beta=$TFCK_GOOGLE_BETA_PROVIDER"` with a separate executable. Only the runner's argument forwarding was tested for beta. All three modules reported zero errors in both symbolic profiles with and without the stable providers. Any error in an unmodified symbolic run fails the trial.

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

tfck analyzed 876 roots from shallow checkouts, including examples and submodules, without running upstream scripts or Terraform. At least three repositories exercised each of JSON configuration, heavy dynamic expansion, `moved`, `import`, `check`, and `ephemeral`. Each matrix ran 3,504 offline and 2,808 RPC diagnoses across both modes and profiles. The rerun attached the supplied stable AWS 6.75.0 and Google 8.12.0 providers by source address; provider versions were not selected from each root's pins. The table compares `15f2f7a` with the merged analyzer, summing errors across variants; the two import tutorial URLs resolve to one revision. The 24 pinned runs are excluded from the table, and all 12 pinned symbolic runs had zero errors. The merged matrix had no crashes, `TFCK_EVAL`, or runs above 10 seconds.

| Repository | Revision | Roots | Symbolic errors | Concrete errors |
| --- | --- | ---: | ---: | ---: |
| [terraform-azurerm-avm-res-compute-virtualmachine](https://github.com/Azure/terraform-azurerm-avm-res-compute-virtualmachine) | `6dda98f7b0f7dd00fd04b67f4b088ef4fdecca98` | 31 | 22 → 0 | 60 → 56 |
| [terraform-azurerm-avm-res-keyvault-vault](https://github.com/Azure/terraform-azurerm-avm-res-keyvault-vault) | `a1ace54103f99467d7ff74ededfa58e0105c4fa5` | 9 | 8 → 0 | 26 → 22 |
| [terraform-azurerm-avm-res-network-applicationgateway](https://github.com/Azure/terraform-azurerm-avm-res-network-applicationgateway) | `3a8a8dcdff4134c7da4e91f285b4cc8b25fac16b` | 18 | 2 → 0 | 8 → 6 |
| [terraform-azurerm-avm-res-network-virtualnetwork](https://github.com/Azure/terraform-azurerm-avm-res-network-virtualnetwork) | `27d44f7edbac1cb49a1c15527707b27f68dc20b8` | 23 | 8 → 2 | 34 → 32 |
| [terraform-azurerm-avm-res-resources-resourcegroup](https://github.com/Azure/terraform-azurerm-avm-res-resources-resourcegroup) | `deda3ab06d259630d7cbc07603a43044aa30ab98` | 5 | 0 → 0 | 4 → 4 |
| [terraform-azurerm-avm-res-storage-storageaccount](https://github.com/Azure/terraform-azurerm-avm-res-storage-storageaccount) | `23136c716dd6f9aa57d9e82c923fbc358e1a106e` | 37 | 34 → 0 | 110 → 100 |
| [cloudposse/terraform-aws-ecs-alb-service-task](https://github.com/cloudposse/terraform-aws-ecs-alb-service-task) | `3257ea5cc24eb4f39a3c134828951530b2c3e225` | 3 | 0 → 32 | 198 → 198 |
| [cloudposse/terraform-aws-eks-cluster](https://github.com/cloudposse/terraform-aws-eks-cluster) | `7b9902e30a559f26daa03b8fe4bdbe6ca9bde6bb` | 3 | 16 → 0 | 72 → 56 |
| [cloudposse/terraform-aws-iam-role](https://github.com/cloudposse/terraform-aws-iam-role) | `1033fc3dad3196ecbee53f426cd8fc916a615721` | 2 | 0 → 0 | 16 → 16 |
| [cloudposse/terraform-aws-rds](https://github.com/cloudposse/terraform-aws-rds) | `0ea40fa3592093c588fffec1cada3ada9b99bce9` | 3 | 8 → 8 | 186 → 186 |
| [cloudposse/terraform-aws-vpc](https://github.com/cloudposse/terraform-aws-vpc) | `3c57536250b0d2d7db1351662a457a1d4ab2a21d` | 5 | 0 → 0 | 44 → 44 |
| [terraform-google-examples](https://github.com/GoogleCloudPlatform/terraform-google-examples) | `3cbbf77898de2b723eaa5fb1837e7b68a70cc44e` | 7 | 90 → 80 | 114 → 104 |
| [learn-terraform-checks](https://github.com/hashicorp-education/learn-terraform-checks) | `f529228bc6dd958b9fcd2518e7d305c60997e64d` | 1 | 4 → 0 | 4 → 0 |
| [learn-terraform-import](https://github.com/hashicorp-education/learn-terraform-import) | `7c3edec5ab8a84858e4a26ffe5e18e2047a09441` | 1 | 0 → 0 | 0 → 0 |
| [learn-terraform-import (redirect)](https://github.com/hashicorp/learn-terraform-import) | `7c3edec5ab8a84858e4a26ffe5e18e2047a09441` | 1 | 0 → 0 | 0 → 0 |
| [learn-terraform-move](https://github.com/hashicorp/learn-terraform-move) | `05e69299719236c870756f7a80d859c6a4f8c4cb` | 2 | 0 → 0 | 4 → 4 |
| [terraform](https://github.com/hashicorp/terraform) | `ff79b3b490ca06ec4acc0003212f46a0e89c9008` | 13 | 26 → 20 | 28 → 22 |
| [terraform-cdk](https://github.com/hashicorp/terraform-cdk) | `a0c56138e2b4c7b6c128bd7ba08a8e317df852af` | 25 | 32 → 32 | 46 → 46 |
| [terraform-guides](https://github.com/hashicorp/terraform-guides) | `081835f17429b7bb9e39a8ca29c68eb0fecd8ce1` | 47 | 662 → 612 | 724 → 672 |
| [terraform-aws-alb](https://github.com/terraform-aws-modules/terraform-aws-alb) | `6c6e48c10d450d01cf6715346e926df0b858efc2` | 7 | 8 → 4 | 16 → 12 |
| [terraform-aws-autoscaling](https://github.com/terraform-aws-modules/terraform-aws-autoscaling) | `6d1bd51670bbc10310a33273aee1fe329da0645b` | 3 | 2 → 0 | 10 → 8 |
| [terraform-aws-cloudfront](https://github.com/terraform-aws-modules/terraform-aws-cloudfront) | `08d61f52ba35837e42f8e4d7e2333c5bca859f9e` | 6 | 16 → 0 | 26 → 10 |
| [terraform-aws-ec2-instance](https://github.com/terraform-aws-modules/terraform-aws-ec2-instance) | `4dfedcdd1f26006009c52439bbadba40a76ddb79` | 4 | 0 → 6 | 0 → 0 |
| [terraform-aws-ecs](https://github.com/terraform-aws-modules/terraform-aws-ecs) | `19e7a5dec5a2f5d052c7896654c9fd512e4ea0c8` | 16 | 0 → 32 | 28 → 28 |
| [terraform-aws-eks](https://github.com/terraform-aws-modules/terraform-aws-eks) | `f057d60777dce405957db9afe9a22cac1783a365` | 19 | 12 → 2 | 108 → 98 |
| [terraform-aws-iam](https://github.com/terraform-aws-modules/terraform-aws-iam) | `f8a3d656c0922572bfb6efa4a6e2cc6193c01f4b` | 24 | 0 → 0 | 18 → 18 |
| [terraform-aws-lambda](https://github.com/terraform-aws-modules/terraform-aws-lambda) | `a3aef1392880f02f6b52bbd553c4d12f565541db` | 25 | 20 → 0 | 32 → 12 |
| [terraform-aws-rds](https://github.com/terraform-aws-modules/terraform-aws-rds) | `175da043429cbbe41c512f976105719f6d0e538c` | 26 | 6 → 0 | 34 → 32 |
| [terraform-aws-route53](https://github.com/terraform-aws-modules/terraform-aws-route53) | `883f987d6bb328c09bd4dfc5a04024534b371d59` | 10 | 0 → 0 | 6 → 6 |
| [terraform-aws-s3-bucket](https://github.com/terraform-aws-modules/terraform-aws-s3-bucket) | `65413ddedcd584e8e7601bc72792a827ec773c23` | 26 | 48 → 0 | 74 → 26 |
| [terraform-aws-secrets-manager](https://github.com/terraform-aws-modules/terraform-aws-secrets-manager) | `f3d3da1c801816563080065c5f37f212c8dee444` | 3 | 8 → 0 | 4 → 0 |
| [terraform-aws-security-group](https://github.com/terraform-aws-modules/terraform-aws-security-group) | `b3c1b2e8beff9671960f874f5569d77c803b0127` | 110 | 0 → 0 | 0 → 0 |
| [terraform-aws-vpc](https://github.com/terraform-aws-modules/terraform-aws-vpc) | `de96717ffa9ef9315ea14687055c0d53f85db5c6` | 19 | 0 → 0 | 16 → 16 |
| [terraform-google-cloud-storage](https://github.com/terraform-google-modules/terraform-google-cloud-storage) | `c7effc0be0f4de78ae45d8d9d426f8478cc397ca` | 5 | 0 → 0 | 40 → 40 |
| [terraform-google-iam](https://github.com/terraform-google-modules/terraform-google-iam) | `9b9eacfa2b4f849b5ef183cf5124b1e72aa72363` | 56 | 0 → 0 | 658 → 658 |
| [terraform-google-kubernetes-engine](https://github.com/terraform-google-modules/terraform-google-kubernetes-engine) | `22bcab5eba6e92cc4f0cec135e1572e7e5a08df5` | 105 | 64 → 36 | 1710 → 1628 |
| [terraform-google-lb-http](https://github.com/terraform-google-modules/terraform-google-lb-http) | `aa5991c527901391e690bae9b5edecec71930f4b` | 33 | 20 → 0 | 212 → 192 |
| [terraform-google-network](https://github.com/terraform-google-modules/terraform-google-network) | `42394da38ac040c7486308a76f5cbdc5491b5780` | 68 | 20 → 4 | 538 → 528 |
| [terraform-google-project-factory](https://github.com/terraform-google-modules/terraform-google-project-factory) | `eeda8a6ece829ceab899fbb528279bb4cff52ff7` | 33 | 0 → 0 | 400 → 400 |
| [terraform-google-service-accounts](https://github.com/terraform-google-modules/terraform-google-service-accounts) | `570caafff32d2cdbaee61069c2d209d6bfc9968e` | 12 | 0 → 0 | 80 → 80 |
| [terraform-google-sql-db](https://github.com/terraform-google-modules/terraform-google-sql-db) | `f91231862cea1a89a8fc342166a47b35f969e469` | 30 | 4 → 4 | 220 → 220 |
| **Total** | | **876** | **1,140 → 874** | **5,908 → 5,580** |

### Collection and count precision follow-up

A separate comparison against `cbd5b91` used 149 compatible symbolic roots from eight AWS repositories (ALB, CloudFront, ECS, EKS, IAM, Lambda, RDS, and S3 bucket), including examples, wrappers and submodules. Both runs attached AWS 6.75.0 explicitly and used read-only checkouts. The same eight error IDs were present before and after. Deferred findings exclude `TFCK_SCHEMA` and `TFCK_MODULE`:

| Code | Before | After |
| --- | ---: | ---: |
| `TFCK-V008` | 535 | 86 |
| `TFCK_DYNAMIC` | 87 | 56 |
| `TFCK_KEYS` | 73 | 42 |
| `TFCK_COUNT` | 9 | 9 |
| `TFCK_SCOPE` | 121 | 121 |
| `TFCK_CONDITION` | 22 | 22 |
| `TFCK-V010` | 1 | 1 |
| **Total** | **848** | **337** |

Most remaining key deferrals are wrapper inputs declared `any`, which do not establish a valid key type. Dynamic blocks still defer when their elements are untyped or their branches do not establish a common shape. All nine count deferrals concern data-source-dependent shapes or guards (seven), or unconstrained numeric inputs (two). The integer proof can follow count values through module arguments, but does not assume a data source is plan-known or contains enough elements for a requested slice.

### Remaining cases

The rerun removed the module-feedback false cycles, the complementary-count type mismatch, and the beta-field errors caused by using the stable schema. The beta executable was unavailable, so its schema checks now defer.

| Symbolic error | Records | Source review |
| --- | ---: | --- |
| `TFCK_EXPRESSION` | 706 | Legacy syntax, remote-state references, incomplete fixtures, binary ZIP inputs to `file()`, and more diagnostics from typed dynamic-block representatives. |
| `TFCK-V006` | 68 | Legacy block forms and values incompatible with the selected schema. |
| `TFCK-V001` | 42 | Arguments absent in the selected schema, including legacy arguments. |
| `TFCK_REFERENCE` | 24 | References to declarations absent from the analyzed sources. |
| `TFCK_DUPLICATE_KEY` | 12 | Duplicate literal keys promoted to errors by the strict profile. |
| `TFCK-V010` | 12 | The attached provider requires arguments omitted by mock-provider import fixtures. |
| `TFCK-V003` | 8 | Configuration sets fields marked computed-only in the selected schema. |
| `TFCK_CYCLE` | 2 | One Azure IPAM resource explicitly depends on itself. |

Remaining diagnostics whose severity is `deferred`, ordered by total frequency across both modes:

| Code | Symbolic | Concrete | Reason |
| --- | ---: | ---: | --- |
| `TFCK_SCHEMA` | 8,676 | 5,906 | No schema for the selected provider source and resource type. |
| `TFCK_MODULE` | 5,578 | 5,134 | The local module directory or matching installed source is unavailable. |
| `TFCK_SCOPE` | 2,050 | 1,988 | The runtime block, provider function, or scoped data validation is not implemented. |
| `TFCK_CONDITION` | 2,282 | 164 | An assertion or condition needs a value not available statically. |
| `TFCK_KEYS` | 1,064 | 296 | Instance keys or their plan-knownness could not be established. |
| `TFCK_DYNAMIC` | 992 | 84 | The analyzer cannot determine a representative element type for a dynamic block. |
| `TFCK_COUNT` | 442 | 228 | An instance count could not be established or bounded. |
| `TFCK-V008` | 378 | 48 | A provider check needs a value not available statically. |
| `TFCK-V010` | 2 | 0 | Provider validation depends on an unknown dynamic block count. |
