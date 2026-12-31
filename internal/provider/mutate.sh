#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
killed=0

mutate() {
    local base=$1 expected=$2 expr
    shift 2
    go test -count=1 "$base.go" "${base}_test.go"
    for expr in "$@"; do
        sed "$expr" "$base.go" > "$scratch/$base.go"
        ! cmp -s "$base.go" "$scratch/$base.go" || exit 1
        printf '{"Replace":{"%s/%s.go":"%s/%s.go"}}' "$PWD" "$base" "$scratch" "$base" > "$scratch/overlay.json"
        if go test -overlay "$scratch/overlay.json" -count=1 "$base.go" "${base}_test.go" > "$scratch/test.log" 2>&1; then
            echo "Surviving mutation: $expr"
            exit 1
        fi
        grep -Eq "^--- FAIL: Test($expected)" "$scratch/test.log" || { cat "$scratch/test.log"; exit 1; }
        killed=$((killed + 1))
        echo "Killed mutation in $base: $expr"
    done
}

mutate range 'Range|Cardinality|ConditionalPresence' \
    's/n >= min/n > min/' 's/n <= max/n < max/' '/return n/s/&&/||/' \
    's/lower >= 2/lower > 2/' 's/upper >= 2/upper > 2/' 's/lower > 0/lower > 1/'
mutate probe_policy ShouldWarnProbe \
    '/return/s/!baselineRejected/baselineRejected/' '/return/s/!baselineIncomplete/baselineIncomplete/' \
    '/return/s/!probeIncomplete/probeIncomplete/' '/return/s/probeRejected/!probeRejected/' '/return/s/!cancelled/cancelled/'
mutate block_policy BlockCardinality \
    '/if maxItems/s/minItems > maxItems || //' '/if maxItems/s/lower > maxItems/lower >= maxItems/' \
    '/if maxItems/s/upper < minItems/upper <= minItems/' '/if maxItems/s/!unknownCount && //' \
    '/deferCheck =/s/lower < minItems/lower <= minItems/' '/deferCheck =/s/unknownCount || //' \
    '/deferCheck =/s/upper > maxItems/upper >= maxItems/' '/deferCheck =/s/maxItems != 0/maxItems == 0/'
mutate details_policy RPCDetailsAllowed \
    '/return/s/!markedInput/markedInput/' '/return/s/!markedConfig/markedConfig/' '/return/s/&&/||/'
mutate package_policy ProviderPackageFailure \
    's/if !hasH1/if hasH1/' 's/if !matches/if matches/' \
    's/if !unique/if unique/' 's/if !readable/if readable/'
mutate cache_policy CacheEntryMatches \
    '/return/s/lockedAddress == address \&\& //' '/return/s/lockedVersion == version \&\& //' \
    '/return/s/lockedHash == hash \&\& //' '/return/s/ \&\& format == schemaCacheFormat//'

cd ../analysis
mutate default_policy DefaultPolicy \
    '/return/s/hasDefault/!hasDefault/' '/return/s/!supplied/supplied/' \
    '/return/s/isNull/!isNull/' '/return/s/!nullable/nullable/'
mutate refine_policy TightenBounds \
    's/if n == minInt64/if n != minInt64/' 's/if n == maxInt64/if n != maxInt64/' \
    's/n--/n++/' 's/n++/n--/' '/setLower =/s/>=/>/' '/setUpper =/s/<=/</'
mutate refine_policy IntegerRangeWitness \
    '/if upperKnown/s/upperKnown && //' '/if lowerKnown/s/lowerKnown && //' \
    '/if upperKnown/s/>/>=/' '/if lowerKnown/s/</<=/'
mutate expansion_policy CountExpansionDecision \
    's/return dep == expansionApply/return dep != expansionApply/' \
    's/dep == expansionUnknown || !proven/!proven/' \
    's/|| !proven/|| proven/'
mutate expansion_policy KeysExpansionDecision \
    's/mapOrObject || stringSet/mapOrObject/' 's/mapOrObject || stringSet/stringSet/'
echo "Killed $killed mutations."
