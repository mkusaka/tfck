#!/usr/bin/env bash
# Prints the share of statements that each kind of test reaches, as a Markdown
# table. It shows where a kind is missing; no share is a goal by itself. Fuzz
# targets run only their seeds. Set TFCK_TERRAFORM to include the comparisons.
set -euo pipefail
cd "$(dirname "$0")/.."
unset TFCK_CROSSCHECK TFCK_CROSSCHECK_SEED # The same inputs each time keep the shares comparable.
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
measure() {
    go test -count=1 -run "$2" -coverpkg=./... -coverprofile="$work/$1" ./... >"$work/log" 2>&1 || { cat "$work/log" >&2; exit 1; }
}
measure all .
measure fuzz '^Fuzz'
# By name: tests over generated or enumerated inputs.
measure generated 'Propert|^TestSymbolic|Crosscheck|^TestMeta|Equivalen|Generated|Differential|^TestTerraform|^TestPartial'
awk '
    FNR == 1 { kind = FILENAME; sub(/.*\//, "", kind); next }
    {
        name = $1
        sub(/:.*/, "", name); sub(/\/[^\/]*$/, "", name); sub(/^github.com\/mkusaka\/tfck\//, "", name)
        if (name ~ /flate125|mutate|fixture|testutil|testdata/) next
        if (!(($1) in size)) { size[$1] = $2; total[name] += $2; total["Total"] += $2 }
        if ($3 > 0 && !((kind, $1) in hit)) { hit[kind, $1] = 1; reached[kind, name] += $2; reached[kind, "Total"] += $2 }
    }
    END {
        print "| Package | All tests | Fuzz seeds | Generated |\n| --- | --- | --- | --- |"
        for (name in total)
            printf "| %s | %.0f%% | %.0f%% | %.0f%% |\n", name, 100 * reached["all", name] / total[name], 100 * reached["fuzz", name] / total[name], 100 * reached["generated", name] / total[name] | "sort"
    }
' "$work/all" "$work/fuzz" "$work/generated"
