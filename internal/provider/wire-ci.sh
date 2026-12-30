#!/usr/bin/env bash
# Opt-in test only. Download and run the pinned local provider source in
# separate processes. Normal checks and release packages never fetch it.
set -euo pipefail
cd "$(dirname "$0")"
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
# HashiCorp local v2.5.3, commit 47a22a41fe30c6efc290d31d77309d96fb0264a2.
digest=41b573749212dea59f06ec8480733ef2dcb3ce48d0cb678c05cfb858405a50f4
curl --fail --silent --show-error --retry 3 --max-time 60 \
    --output "$scratch/source.zip" \
    https://codeload.github.com/hashicorp/terraform-provider-local/zip/refs/tags/v2.5.3
(cd "$scratch" && echo "$digest  source.zip" | shasum -a 256 --check)
unzip -q "$scratch/source.zip" -d "$scratch"
LOCAL_PROVIDER_SOURCE="$scratch/terraform-provider-local-2.5.3" bash wire.sh
