#!/usr/bin/env bash
# Fuzzes every target of every package for a while: fuzz.sh [SECONDS]
set -euo pipefail
cd "$(dirname "$0")/.."
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
cache=$(go env GOCACHE)/fuzz
for package in $(go list ./...); do
    # "go test -fuzz" links the same binary again for each target. With -c,
    # -fuzz only adds the instrumentation. The flags below are those that
    # "go test" passes.
    rm -f "$scratch/fuzz.test"
    go test -c -fuzz=. -o "$scratch/fuzz.test" "$package"
    [ -e "$scratch/fuzz.test" ] || continue # The package has no tests.
    cd "$(go list -f '{{.Dir}}' "$package")"
    targets=$("$scratch/fuzz.test" -test.list '^Fuzz')
    for target in $targets; do
        echo "$package $target"
        "$scratch/fuzz.test" -test.paniconexit0 -test.timeout=10m -test.fuzzcachedir="$cache/$package" \
            -test.run='^$' -test.fuzz="^$target\$" -test.fuzztime="${1:-8}s" -test.fuzzminimizetime=10x -test.parallel=2
    done
    cd "$OLDPWD"
done
