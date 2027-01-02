#!/usr/bin/env bash
# Write published modules in other forms that mean the same, and compare what
# tfck reports. A difference is a false alarm or a miss in one of the forms.
#
#     rewrites.sh COUNT SEED
#
# It takes COUNT directories of these repositories, others for each seed. No
# Terraform is needed, and nothing is planned.
set -euo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export TFCK_CACHE_DIR="$work/schemas"
go build -o "$work/tfck" ./cmd/tfck
modules=(
    terraform-aws-modules/terraform-aws-eks@f057d60777dce405957db9afe9a22cac1783a365
    terraform-aws-modules/terraform-aws-ecs@19e7a5dec5a2f5d052c7896654c9fd512e4ea0c8
    terraform-aws-modules/terraform-aws-s3-bucket@65413ddedcd584e8e7601bc72792a827ec773c23
    terraform-aws-modules/terraform-aws-lambda@a3aef1392880f02f6b52bbd553c4d12f565541db
    terraform-aws-modules/terraform-aws-autoscaling@6d1bd51670bbc10310a33273aee1fe329da0645b
    terraform-aws-modules/terraform-aws-cloudfront@08d61f52ba35837e42f8e4d7e2333c5bca859f9e
    terraform-aws-modules/terraform-aws-rds@175da043429cbbe41c512f976105719f6d0e538c
    terraform-aws-modules/terraform-aws-iam@f8a3d656c0922572bfb6efa4a6e2cc6193c01f4b
    cloudposse/terraform-aws-ecs-alb-service-task@3257ea5cc24eb4f39a3c134828951530b2c3e225
    aws-ia/terraform-aws-vpc@afe3b07d98fc9b1d22564eb6218fb5ef94c890a5
    terraform-google-modules/terraform-google-kubernetes-engine@22bcab5eba6e92cc4f0cec135e1572e7e5a08df5
    terraform-google-modules/terraform-google-network@42394da38ac040c7486308a76f5cbdc5491b5780
    terraform-google-modules/terraform-google-lb-http@aa5991c527901391e690bae9b5edecec71930f4b
    terraform-google-modules/terraform-google-project-factory@eeda8a6ece829ceab899fbb528279bb4cff52ff7
    Azure/terraform-azurerm-avm-res-storage-storageaccount@23136c716dd6f9aa57d9e82c923fbc358e1a106e
    Azure/terraform-azurerm-avm-res-compute-virtualmachine@6dda98f7b0f7dd00fd04b67f4b088ef4fdecca98
    Azure/terraform-azurerm-avm-res-network-applicationgateway@3a8a8dcdff4134c7da4e91f285b4cc8b25fac16b
    Azure/terraform-azurerm-aks@58ffc7c71a36871dc955ded13816fd29ac798791
)
for module in "${modules[@]}"; do
    dir="$work/$(basename "${module%@*}")"
    git init -q "$dir"
    git -C "$dir" fetch -q --depth 1 "https://github.com/${module%@*}" "${module#*@}"
    git -C "$dir" checkout -q FETCH_HEAD
done
find "$work" -name '*.tf' -not -path '*/examples/*' -not -path '*/test*/*' -exec dirname {} \; | sort -u >"$work/all"
chosen=$(python3 -c 'import random, sys
dirs = open(sys.argv[1]).read().split()
print("\n".join(random.Random(int(sys.argv[3])).sample(dirs, min(int(sys.argv[2]), len(dirs)))))' "$work/all" "$1" "$2")
while IFS= read -r dir; do
    "$work/tfck" init "$dir" </dev/null >"$work/log" 2>&1 || { cat "$work/log" >&2; exit 1; }
done <<<"$chosen"
TFCK_META_MODULES="$chosen" go test ./internal/crosscheck -run '^TestMetaModules$' -count=1 -v -timeout 12m
