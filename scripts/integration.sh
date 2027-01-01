#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../internal/provider"
platform=$(go env GOHOSTOS)_$(go env GOHOSTARCH)
# Release archive digests from HashiCorp's versioned SHA256SUMS.
case "$platform" in
    linux_amd64)
        sdk_hash=0f1ec65101fa35050978d483d6e8916664b7556800348456ff3d09454ac1eae2
        local_hash=40d9dfc9c549e406b5aab73c023aa485633c1b6b730c933d7bcc2fa67fd1ae6e
        random_hash=7b8434212eef0f8c83f5a90c6d76feaf850f6502b61b53c329e85b3b281cba34
        ;;
    linux_arm64)
        sdk_hash=6db9db2a1819e77b1642ec3b5e95042b202aee8151a0256d289f2e141bf3ceb3
        local_hash=f4c6b3eb8f39105004cf720e202f04f57e3578441cfb76ca27611139bc116a82
        random_hash=dc76e4326aec2490c1600d6871a95e78f9050f9ce427c71707ea412a2f2f1a62
        ;;
    darwin_arm64)
        sdk_hash=719dfd97bb9ddce99f7d741260b8ece2682b363735c764cac83303f02386075a
        local_hash=e0dafdd4500bec23d3ff221e3a9b60621c5273e5df867bc59ef6b7e41f5c91f6
        random_hash=1e86bcd7ebec85ba336b423ba1db046aeaa3c0e5f921039b3f1a6fc2f978feab
        ;;
    *)
        echo "Unsupported provider integration platform" >&2
        exit 1
        ;;
esac
scratch=$(mktemp -d)
scratch=$(cd "$scratch" && pwd -P)
trap 'rm -rf "$scratch"' EXIT
install_provider() {
    local name=$1 version=$2 hash=$3 target=$4
    local zip="terraform-provider-${name}_${version}_${platform}.zip"
    curl --fail --silent --show-error --retry 3 --max-time 90 --output "$scratch/archive.zip" \
        "https://releases.hashicorp.com/terraform-provider-$name/$version/$zip"
    (cd "$scratch" && echo "$hash  archive.zip" | shasum -a 256 --check)
    unzip -p "$scratch/archive.zip" "terraform-provider-${name}_v${version}*" > "$scratch/$target"
    chmod 700 "$scratch/$target"
}
install_provider local 2.1.0 "$sdk_hash" sdk
install_provider local 2.5.3 "$local_hash" local
install_provider random 3.7.2 "$random_hash" random
go build -o "$scratch/fixture" ./fixture
go build -trimpath -o "$scratch/tfck" ../../cmd/tfck
TFCK_TEST_SDK="$scratch/sdk" TFCK_TEST_CLI="$scratch/tfck" TFCK_TEST_FIXTURE="$scratch/fixture" TFCK_TEST_LOCAL="$scratch/local" TFCK_TEST_RANDOM="$scratch/random" go test -v -count=1 -run '^Test(LiveProvider|LiveSDK|ProviderCLI|ProviderCLIRPCPrivacy)$' .
(cd ../.. && TFCK_TEST_FIXTURE="$scratch/fixture" TFCK_SCOPE_PROVIDER="$scratch/fixture" go test -count=1 ./internal/analysis ./cmd/tfck)
