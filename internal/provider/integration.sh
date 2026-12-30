#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
install_provider() {
    local name=$1 version=$2 hash=$3
    local zip="terraform-provider-${name}_${version}_linux_amd64.zip"
    curl --fail --silent --show-error --retry 3 --output "$scratch/archive.zip" \
        "https://releases.hashicorp.com/terraform-provider-$name/$version/$zip"
    unzip -p "$scratch/archive.zip" "terraform-provider-${name}_v${version}*" > "$scratch/$name"
    (cd "$scratch" && echo "$hash  $name" | sha256sum --check)
    chmod 700 "$scratch/$name"
}
install_provider local 2.5.3 b9c014df5f8ac6033dcbe7ae2a70fa611266ba61c2c7a0db2248690ab72c7b79
install_provider random 3.7.2 b2e1c417324b1100b67360e044d69636043320ffe024d0546f18b74ed99a7c39
go build -o "$scratch/fixture" ./fixture
TFCK_TEST_FIXTURE="$scratch/fixture" TFCK_TEST_LOCAL="$scratch/local" TFCK_TEST_RANDOM="$scratch/random" go test -v -count=1 -run '^TestLiveProvider$' .
