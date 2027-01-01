#!/usr/bin/env bash
# Download and run the pinned local provider sources in separate test
# processes. The analyzer and release packages never fetch these sources.
set -euo pipefail
cd "$(dirname "$0")/../internal/provider"
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
wire_check() {
    local family=$1 version=$2 digest=$3
    curl --fail --silent --show-error --retry 3 --max-time 90 \
        --output "$scratch/source.zip" \
        "https://codeload.github.com/hashicorp/terraform-provider-local/zip/refs/tags/v$version"
    (cd "$scratch" && echo "$digest  source.zip" | shasum -a 256 --check)
    unzip -q "$scratch/source.zip" -d "$scratch"
    LOCAL_PROVIDER_SOURCE="$scratch/terraform-provider-local-$version" bash ../../scripts/wire.sh "$family"
}
# HashiCorp local v2.5.3, commit 47a22a41fe30c6efc290d31d77309d96fb0264a2.
wire_check framework 2.5.3 41b573749212dea59f06ec8480733ef2dcb3ce48d0cb678c05cfb858405a50f4
# HashiCorp local v2.1.0, commit 0885ebe56201d4aba9e0d33cd01a79acea06a6df.
wire_check sdk 2.1.0 39e77e35ca3affd3145fb0d1fb8002be5f52bffb7ed0aba41a046562015f647e
