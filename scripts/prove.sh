#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../internal/provider"
# Upstream commit baa53cc, published by viperproject/gobra Actions run 50107929674.
image=ghcr.io/viperproject/gobra@sha256:75b509bddc95d31953335de568f3cb91e9d66f361835595b4890197518c2eb92
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
functions=0
contracts=0
# Generate the verifier input directly from annotated production Go.
extract() {
    local source=$1 postconditions=$2 name
    local file="$scratch/$(basename "$source" .go).gobra"
    shift 2
    sed -E -e 's#^([[:blank:]]*)// *@ #\1#' -e 's#/\*@ (.*) @\*/#\1#' "$source" > "$file"
    for name in "$@"; do
        grep -q "^func $name(" "$file"
    done
    test "$(grep -c '^ensures ' "$file")" -eq "$postconditions"
    functions=$((functions + $#))
    contracts=$((contracts + postconditions))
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
extract rpc_count_policy.go 5 rpcCountFinding
extract ../analysis/finding_policy.go 7 findingCertainty expansionSlot
extract ../analysis/case_policy.go 5 caseFinding
extract ../analysis/rules_policy.go 4 applyLevel
extract ../analysis/bounds_policy.go 11 addLengths eitherBounds distinctLower meetBounds
extract ../graph/spread_policy.go 4 Spread
extract ../marks/status_policy.go 3 joinStatus
extract ../analysis/compare_policy.go 1 expansionLosesInstances
extract ../fix/edit_policy.go 10 overlaps changesConflict keepGap
extract ../lsp/text_policy.go 10 clampByteRange consumeColumn
extract ../lsp/removal_policy.go 31 isBlank lineStart lineEnd skipBlanks startsComment ownLines pastBlankLine commentsAbove
extract ../fix/gap_policy.go 10 gapStep projectGap
extract ../fix/hunk_policy.go 6 nextHunk
extract count_policy.go 6 blockCounts
extract ../analysis/name_policy.go 3 asciiIdentifier
extract ../../cmd/tfck/exit_policy.go 4 reportExit
extract ../../cmd/tfck/level_policy.go 4 showFinding
extract ../analysis/format_policy.go 5 formatVerbs formatFlag
verify range.gobra probe_policy.gobra block_policy.gobra package_policy.gobra cache_policy.gobra details_policy.gobra rpc_count_policy.gobra count_policy.gobra
verify default_policy.gobra refine_policy.gobra expansion_policy.gobra finding_policy.gobra case_policy.gobra rules_policy.gobra
verify bounds_policy.gobra
verify spread_policy.gobra
verify status_policy.gobra
verify compare_policy.gobra
verify edit_policy.gobra gap_policy.gobra
verify hunk_policy.gobra
verify name_policy.gobra
verify text_policy.gobra
verify removal_policy.gobra
verify exit_policy.gobra level_policy.gobra
verify format_policy.gobra
echo "Verified $functions production functions and $contracts postconditions."
