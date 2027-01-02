#!/usr/bin/env bash
# Runs unchecked.py and mistakes.py on public modules at fixed commits:
# mistakes.sh COUNT SEED
# Their providers are the current ones, downloaded once.
set -euo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
terraform=$(command -v "${TFCK_TERRAFORM:-terraform}")
go build -o "$work/tfck" ./cmd/tfck
modules=(
    terraform-aws-modules/terraform-aws-vpc@de96717ffa9ef9315ea14687055c0d53f85db5c6
    terraform-aws-modules/terraform-aws-sqs@41bedbc519680ed5bcdb3884f713b05110dab27e
    terraform-aws-modules/terraform-aws-dynamodb-table@0be573f36fa436cc2953a2615eba89239c033e6c
    terraform-google-modules/terraform-google-address@f47d5285cdb1566da5178087a5e99c7ec1f9d121
    terraform-google-modules/terraform-google-cloud-storage@c7effc0be0f4de78ae45d8d9d426f8478cc397ca
    terraform-google-modules/terraform-google-pubsub@ff4789090504c5eee08cc861b398d4de76470e0b
)
dirs=()
for module in "${modules[@]}"; do
    dir="$work/$(basename "${module%@*}")"
    git init -q "$dir"
    git -C "$dir" fetch -q --depth 1 "https://github.com/${module%@*}" "${module#*@}"
    git -C "$dir" checkout -q FETCH_HEAD
    dirs+=("$dir")
done
# Terraform cannot fill the cache from several processes at once.
export TF_PLUGIN_CACHE_DIR="$work/plugins" TF_PLUGIN_CACHE_MAY_BREAK_DEPENDENCY_LOCK_FILE=1 TFCK_CACHE_DIR="$work/schemas"
mkdir "$TF_PLUGIN_CACHE_DIR"
for dir in "${dirs[@]}"; do
    "$terraform" -chdir="$dir" init -backend=false -input=false >/dev/null
    "$work/tfck" init "$dir" --provider-source >"$work/log" 2>&1 || { cat "$work/log" >&2; exit 1; }
done
# Examples call other modules as well. Without them, unchecked.py counts each
# call, as for an example that does not match the version it asks for.
for dir in "${dirs[@]}"; do
    for example in $(grep -lrE --include='*.tf' '^ *source *= *"[^./]' "$dir/examples" | xargs -n 1 dirname | sort -u); do
        "$work/tfck" init "$example" >"$work/log" 2>&1 || { echo "Cannot initialize ${example#"$work/"}"; cat "$work/log"; } >&2
    done
done
python3 scripts/unchecked.py "$work/tfck" scripts/unchecked.json "${dirs[@]}" || failed=1
# Terraform found 1,357 such errors in a longer run, and tfck all of them.
python3 scripts/mistakes.py --allow 2 "$terraform" "$work/tfck" "$1" "$2" "${dirs[@]}" || failed=1
exit "${failed:-0}"
