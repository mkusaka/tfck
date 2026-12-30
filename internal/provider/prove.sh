#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
# Use the upstream image tagged for a specific Gobra source revision.
image=ghcr.io/viperproject/gobra:sha-baa53cc
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
# The Gobra input is generated directly from production Go.
sed -E 's#^// *@ ##' range.go > "$scratch/range.gobra"
docker run --rm --network=none --volume "$scratch:/input:ro" "$image" -i /input/range.gobra
