#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
platform=$(go env GOHOSTOS)_$(go env GOHOSTARCH)
# Release archive digests from HashiCorp's versioned SHA256SUMS.
case "$platform" in
    linux_amd64)
        local_hash=40d9dfc9c549e406b5aab73c023aa485633c1b6b730c933d7bcc2fa67fd1ae6e
        random_hash=7b8434212eef0f8c83f5a90c6d76feaf850f6502b61b53c329e85b3b281cba34
        ;;
    linux_arm64)
        local_hash=f4c6b3eb8f39105004cf720e202f04f57e3578441cfb76ca27611139bc116a82
        random_hash=dc76e4326aec2490c1600d6871a95e78f9050f9ce427c71707ea412a2f2f1a62
        ;;
    darwin_arm64)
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
    local name=$1 version=$2 hash=$3
    local zip="terraform-provider-${name}_${version}_${platform}.zip"
    curl --fail --silent --show-error --retry 3 --max-time 90 --output "$scratch/archive.zip" \
        "https://releases.hashicorp.com/terraform-provider-$name/$version/$zip"
    (cd "$scratch" && echo "$hash  archive.zip" | shasum -a 256 --check)
    unzip -p "$scratch/archive.zip" "terraform-provider-${name}_v${version}*" > "$scratch/$name"
    chmod 700 "$scratch/$name"
}
install_provider local 2.5.3 "$local_hash"
install_provider random 3.7.2 "$random_hash"
go build -o "$scratch/fixture" ./fixture
go build -trimpath -o "$scratch/tfck" ../../cmd/tfck
TFCK_TEST_CLI="$scratch/tfck" TFCK_TEST_FIXTURE="$scratch/fixture" TFCK_TEST_LOCAL="$scratch/local" TFCK_TEST_RANDOM="$scratch/random" go test -v -count=1 -run '^Test(LiveProvider|ProviderCLI)$' .
