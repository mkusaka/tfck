#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
# Upstream commit baa53cc, published by viperproject/gobra Actions run 50107929674.
image=ghcr.io/viperproject/gobra@sha256:75b509bddc95d31953335de568f3cb91e9d66f361835595b4890197518c2eb92
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
# Generate the verifier input directly from annotated production Go.
extract() {
    local source=$1 postconditions=$2 name
    local file="$scratch/$(basename "$source" .go).gobra"
    shift 2
    sed -E 's#^([[:blank:]]*)// *@ #\1#' "$source" > "$file"
    for name in "$@"; do
        grep -q "^func $name(" "$file"
    done
    test "$(grep -c '^ensures ' "$file")" -eq "$postconditions"
}

verify() {
    if [[ -n "${GOBRA_JAR:-}" ]]; then
        : "${Z3_EXE:?Specify the matching Z3 executable}"
        (cd "$scratch" && java -XX:ActiveProcessorCount=2 -Xmx384m -Xss8m -jar "$GOBRA_JAR" --overflow -i "$@") 2>&1 | tee "$scratch/result.log"
    else
        local files=() file
        for file in "$@"; do
            files+=("/input/$file")
        done
        docker run --rm --network=none --volume "$scratch:/input:ro" "$image" --overflow -i "${files[@]}" 2>&1 | tee "$scratch/result.log"
    fi
    grep -Fq 'Gobra found 0 errors.' "$scratch/result.log"
}

extract ../analysis/default_policy.go 4 useDefault
extract ../analysis/refine_policy.go 14 tightenBounds integerRangeWitness
extract range.go 7 inRange cardinality conditionalPresence
extract probe_policy.go 1 shouldWarnProbe
extract block_policy.go 4 blockCardinality
extract package_policy.go 5 providerPackageFailure
extract cache_policy.go 1 cacheEntryMatches
extract details_policy.go 1 rpcDetailsAllowed
extract ../analysis/expansion_policy.go 6 countExpansionDecision keysExpansionDecision
verify range.gobra probe_policy.gobra block_policy.gobra package_policy.gobra cache_policy.gobra details_policy.gobra
verify default_policy.gobra refine_policy.gobra expansion_policy.gobra
echo 'Verified 13 production functions and 43 postconditions.'
