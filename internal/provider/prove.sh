#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
# Upstream commit baa53cc, published by viperproject/gobra Actions run 50107929674.
image=ghcr.io/viperproject/gobra@sha256:75b509bddc95d31953335de568f3cb91e9d66f361835595b4890197518c2eb92
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
# Generate the verifier input directly from annotated production Go.
sed -E 's#^// *@ ##' range.go > "$scratch/range.gobra"
for name in inRange cardinality conditionalPresence; do
    grep -q "^func $name(" "$scratch/range.gobra"
done
test "$(grep -c '^ensures ' "$scratch/range.gobra")" -ge 7
docker run --rm --network=none --volume "$scratch:/input:ro" "$image" -i /input/range.gobra 2>&1 | tee "$scratch/result.log"
grep -Fq 'Gobra found 0 errors.' "$scratch/result.log"
