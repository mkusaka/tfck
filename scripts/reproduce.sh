#!/usr/bin/env bash
# Compare two clean source trees on one Linux builder. TARGETS is inherited
# by release.sh, which defaults to the complete six-platform matrix.
set -euo pipefail
umask 022
cd "$(dirname "$0")/.."
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
export LC_ALL=C

# Freeze only the build inputs, then copy them before either build starts.
# Neither checkout metadata nor pre-existing archives participate.
mkdir -p "$stage/first/scripts"
cp -R cmd internal go.mod go.sum LICENSE README.md "$stage/first/"
cp scripts/release.sh "$stage/first/scripts/"
cp -R "$stage/first" "$stage/second"
for tree in first second; do
  (cd "$stage/$tree" && bash scripts/release.sh)
done

first="$stage/first/dist"
second="$stage/second/dist"
if ! cmp -s "$first/SHA256SUMS" "$second/SHA256SUMS"; then
  echo 'Release checksum manifests differ' >&2
  exit 1
fi
shopt -s nullglob
archives=("$first"/*.tar.gz "$first"/*.zip)
copies=("$second"/*.tar.gz "$second"/*.zip)
if (( ${#archives[@]} == 0 || ${#archives[@]} != ${#copies[@]} )); then
  echo 'Missing or inconsistent release archives' >&2
  exit 1
fi
for archive in "${archives[@]}"; do
  name=${archive##*/}
  if ! cmp -s "$archive" "$second/$name"; then
    echo "Release archive differs: $name" >&2
    exit 1
  fi
done

# Publish only after the entire selection passes. Keep the manifest last.
mkdir -p dist
mv "${archives[@]}" "$first/SHA256SUMS" dist/
(cd dist && sha256sum --check SHA256SUMS)
