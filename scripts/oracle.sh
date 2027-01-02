#!/usr/bin/env bash
# Asks current providers about every limit that tfck reads from their source.
# It downloads them and their source, but configures nothing and needs no
# credentials. Arguments are providers of the public registry, such as
# hashicorp/aws, or hashicorp/aws=25000 to fail if it confirms fewer limits:
# what a provider writes in another way is no longer read, and nothing else
# would tell.
set -euo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export TFCK_CACHE_DIR="$work/cache"
go build -o "$work/tfck" ./cmd/tfck
for argument in "${@:-hashicorp/aws}"; do
  name=${argument%%=*}
  least=1
  if [ "$argument" != "$name" ]; then least=${argument#*=}; fi
  root="$work/${name//\//-}"
  mkdir "$root"
  printf 'terraform {\n  required_providers {\n    x = { source = "%s" }\n  }\n}\n' "$name" > "$root/main.tf"
  "$work/tfck" init "$root" --provider-source --keep-providers
  binary=$(find -L "$root/.terraform" -type f -name 'terraform-provider-*' | head -n 1)
  version=$(sed -n 's/^ *version *= *"\(.*\)"$/\1/p' "$root/.terraform.lock.hcl")
  address=$(printf %s "registry.terraform.io/$name" | tr '[:upper:]' '[:lower:]')
  TFCK_ORACLE_LEAST="$least" TFCK_ORACLE_PROVIDER="$binary" TFCK_ORACLE_CACHE="$TFCK_CACHE_DIR" TFCK_ORACLE_ADDRESS="$address $version" \
    go test ./internal/provider -run '^TestLimitsMatchProvider$' -count=1 -v
done
