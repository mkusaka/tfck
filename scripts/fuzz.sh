#!/usr/bin/env bash
# Fuzzes every target of every package for a while: fuzz.sh [SECONDS]
set -euo pipefail
cd "$(dirname "$0")/.."
for package in $(go list ./...); do
    for target in $(go test "$package" -list '^Fuzz' | grep '^Fuzz' || true); do
        go test "$package" -run '^$' -fuzz "^$target\$" -fuzztime="${1:-8}s" -fuzzminimizetime=10x -parallel=2
    done
done
