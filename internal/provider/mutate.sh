#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
go test -count=1 range.go range_test.go
for expr in 's/n >= min/n > min/' 's/n <= max/n < max/' '/return n/s/&&/||/' 's/low >= 2/low > 2/' 's/high >= 2/high > 2/' 's/low > 0/low > 1/'; do
    sed "$expr" range.go > "$scratch/range.go"
    ! cmp -s range.go "$scratch/range.go" || exit 1
    printf '{"Replace":{"%s/range.go":"%s/range.go"}}' "$PWD" "$scratch" > "$scratch/overlay.json"
    if go test -overlay "$scratch/overlay.json" -count=1 range.go range_test.go > "$scratch/test.log" 2>&1; then
        echo "Surviving mutation: $expr"
        exit 1
    fi
    grep -Eq '^--- FAIL: Test(Range|Cardinality|ConditionalPresence)' "$scratch/test.log" || { cat "$scratch/test.log"; exit 1; }
    echo "Killed mutation: $expr"
done
