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

mutate rpc_count_policy RPCCountFinding \
    's/if attributeEnd/if !attributeEnd/' 's/unlocated || exact/exact/' \
    's/else if exact/else if !exact/' 's/= level, descendant/= level, false/' \
    's/level == "error"/level != "error"/'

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
mutate finding_policy FindingCertainty \
    's/if level == "deferred"/if level != "deferred"/' 's/if conditional/if !conditional/' \
    's/return "definite"/return "possible"/'
mutate finding_policy ExpansionSlot \
    's/remaining == 0/remaining == 1/' 's/return 0, false/return 0, true/' \
    's/remaining - 1/remaining/' 's/return 0, false/return 1, false/'
mutate bounds_policy AddLengths \
    's/return limit/return a/' 's/return a + b/return a/' 's/b > limit-a/b < limit-a/'
mutate bounds_policy BoundsOperations \
    's/bLower < lower/bLower > lower/' 's/bUpper > upper/bUpper < upper/' 's/bLower > lower/bLower < lower/' 's/if lower > upper/if lower < upper/'
mutate bounds_policy DistinctLower \
    's/lower > 0/lower > 1/' 's/result = 1/result = 0/'
mutate compare_policy ExpansionLosesInstances \
    's/from != to/from == to/' 's/from == "for_each" || to/from == "for_each" \&\& to/'
mutate case_policy CaseFinding \
    's/if !supplied \&\& inputError/if inputError/' 's/if !supplied \&\& inputError/if !supplied/' \
    's/(supplied || !condition)/!condition/' 's/(supplied || !condition) \&\& //' 's/ \&\& definite//' 's/ \&\& !known, false/, false/'
mutate rules_policy ApplyLevel \
    's/if syntaxError || level == ""/if level == ""/' 's/if level == "off"/if level == "never"/' \
    's/if severity == "deferred"/if severity == "never"/' 's/return severity, true/return level, true/' 's/return level, false/return severity, false/'

cd ../marks
mutate status_policy JoinStatus \
    's/if a == "error" || b == "error"/if a == "error"/' 's/if a == "error" || b == "error"/if b == "error"/' \
    's/if a == "deferred" || b == "deferred"/if a == "deferred"/' 's/if a == "deferred" || b == "deferred"/if b == "deferred"/'

cd ../fix
mutate edit_policy Overlaps \
    's/return b.Start < a.End/return b.Start <= a.End/' \
    's/if a.Start > b.Start/if a.Start < b.Start/' '/return true/s/true/false/'
mutate edit_policy ChangesConflict \
    's/if overlaps(a\[i\].Span, b\[j\].Span)/if !overlaps(a[i].Span, b[j].Span)/' \
    's/if a\[i\].Start < b\[j\].Start/if a[i].Start > b[j].Start/' \
    's/for i < len(a) \&\& j < len(b)/for i+1 < len(a) \&\& j < len(b)/'
mutate edit_policy KeepGap \
    's/src\[from:to\]/src[0:to]/' 's/src\[from:to\]/src[from:from]/' \
    '/return append/s/ dst,/ dst[:0],/'

cd ../analysis
mutate format_policy FormatVerbs \
    "/if c == '\['/s/ || c == '\*'//" "/return c ==/s/ || c == '#'//" "/if c != '%'/s/!=/==/" \
    's/^\t*verb = false$/verb = true/' 's/if verb {/if !verb {/'

cd ../lsp
mutate text_policy ClampByteRange \
    's/start = a/start = 0/' 's/end = b/end = start/' 's/start = 0/start = size/' \
    's/start = size/start = 0/' 's/end = start/end = size/' 's/end = size/end = start/'
mutate text_policy ConsumeColumn \
    's/remaining < width/remaining <= width/' 's/remaining - width/remaining - 1/' \
    's/return 0, false/return 1, false/'

cd ../graph
mutate spread_policy Spread \
    's/for changed {/if changed {/' 's/^\t*changed = true$/changed = false/' 's/edges\[i\].To\] \&\&/edges[i].From] \&\&/'
cd ../../cmd/tfck
mutate exit_policy ReportExit \
    's/return 2/return 0/' 's/return 1/return 3/' 's/return 3/return 1/' \
    's/return 0/return 4/' 's/errors ||/!errors ||/' \
    's/failOnWarning \&\& warnings/failOnWarning || warnings/' 's/deferred \&\& requireComplete/deferred || requireComplete/'
mutate level_policy ShowFinding \
    '/return level ==/s/==/!=/' 's/level != "error" || //' 's/ || severity == "error"//' 's/if severity == "info"/if severity != "info"/'
echo "Killed $killed mutations."
