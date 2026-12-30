#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
go test -count=1 -run '^TestConstraintBoundaries$' .
for expr in 's/n >= min/n > min/' 's/n <= max/n < max/' 's/&&/||/'; do
    sed "/return/$expr" range.go > "$scratch/range.go"
    ! cmp -s range.go "$scratch/range.go" || exit 1
    printf '{"Replace":{"%s/range.go":"%s/range.go"}}' "$PWD" "$scratch" > "$scratch/overlay.json"
    if go test -overlay "$scratch/overlay.json" -count=1 -run '^TestConstraintBoundaries$' . > "$scratch/test.log" 2>&1; then
        echo "Surviving mutation: $expr"
        exit 1
    fi
    grep -q '^--- FAIL: TestConstraintBoundaries' "$scratch/test.log" || { cat "$scratch/test.log"; exit 1; }
    echo "Killed mutation: $expr"
done
