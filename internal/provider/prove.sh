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
sed -E 's#^// *@ ##' ../analysis/default_policy.go > "$scratch/default_policy.gobra"
grep -q '^func useDefault(' "$scratch/default_policy.gobra"
test "$(grep -c '^ensures ' "$scratch/default_policy.gobra")" -ge 4
for file in default_policy.gobra range.gobra; do
    if [[ -n "${GOBRA_JAR:-}" ]]; then
        : "${Z3_EXE:?Specify the matching Z3 executable}"
        (cd "$scratch" && java -XX:ActiveProcessorCount=2 -Xmx384m -Xss8m -jar "$GOBRA_JAR" -i "$file") 2>&1 | tee "$scratch/result.log"
    else
        docker run --rm --network=none --volume "$scratch:/input:ro" "$image" -i "/input/$file" 2>&1 | tee "$scratch/result.log"
    fi
    grep -Fq 'Gobra found 0 errors.' "$scratch/result.log"
done
