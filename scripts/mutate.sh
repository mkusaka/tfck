#!/usr/bin/env bash
# The tests must notice every change of a decision that is proven or small.
# --allow counts changes without an effect, such as < for <= where both sides
# are equal.
set -euo pipefail
cd "$(dirname "$0")/.."
go build -o "${TMPDIR:-/tmp}/tfck-mutate" ./internal/mutate
mutate() { "${TMPDIR:-/tmp}/tfck-mutate" -jobs "$(getconf _NPROCESSORS_ONLN)" "$@"; }
mutate -file '_policy' -allow 11 internal/analysis
mutate -file '_policy|^range' -allow 1 internal/provider
mutate -file '_policy' -allow 5 internal/fix
mutate -file '_policy' -allow 4 internal/lsp
mutate -file '_policy' cmd/tfck
mutate internal/graph
mutate -by internal/analysis -allow 4 internal/marks
mutate -allow 1 internal/selector
mutate -allow 8 internal/query
mutate -allow 12 internal/docsearch
mutate -allow 60 internal/pattern
mutate -allow 30 internal/builtin
