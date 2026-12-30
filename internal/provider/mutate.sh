#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT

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
        echo "Killed mutation in $base: $expr"
    done
}

mutate range 'Range|Cardinality|ConditionalPresence' \
    's/n >= min/n > min/' 's/n <= max/n < max/' '/return n/s/&&/||/' \
    's/lower >= 2/lower > 2/' 's/upper >= 2/upper > 2/' 's/lower > 0/lower > 1/'

cd ../analysis
mutate default_policy DefaultPolicy \
    '/return/s/hasDefault/!hasDefault/' '/return/s/!supplied/supplied/' \
    '/return/s/isNull/!isNull/' '/return/s/!nullable/nullable/'
