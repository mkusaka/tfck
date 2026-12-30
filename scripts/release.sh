#!/usr/bin/env bash
# Build on a Linux runner with Go, GNU tar, gzip, and zip installed.
set -euo pipefail
umask 022
cd "$(dirname "$0")/.."
platforms="linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64"
targets=${TARGETS:-"$platforms"}
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
mkdir -p dist "$stage/files"
export CGO_ENABLED=0
shopt -s nullglob
export TZ=UTC LC_ALL=C
notices="$stage/files/THIRD_PARTY_NOTICES.txt"
{
  printf 'Go standard library and runtime\n\n'
  cat "$(go env GOROOT)/LICENSE"
  printf "\nGo 1.25.8 DEFLATE writer (compatibility implementation)\n"
  cat internal/builtin/flate125/LICENSE
} > "$notices"

for target in $targets; do
  if [[ " $platforms " != *" $target "* ]]; then
    echo 'Unknown release target' >&2
    exit 1
  fi
done
# Use the same notices for standalone builds and the complete release matrix.
for target in $platforms; do
  GOOS=${target%/*} GOARCH=${target#*/} go list -mod=readonly -deps -f \
    '{{with .Module}}{{if not .Main}}{{if .Replace}}{{.Replace.Path}} {{.Replace.Version}} {{.Replace.Dir}}{{else}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}{{end}}' ./cmd/tfck
done | LC_ALL=C sort -u > "$stage/modules"
while read -r module version folder; do
  [[ -n "$module" ]] || continue
  files=("$folder"/LICENSE* "$folder"/LICENCE* "$folder"/COPYING*)
  if (( ${#files[@]} == 0 )); then
    echo "Missing license for $module" >&2
    exit 1
  fi
  printf '\n\n%s %s\n' "$module" "$version" >> "$notices"
  for file in "${files[@]}" "$folder"/NOTICE*; do
    [[ -f "$file" ]] && cat "$file" >> "$notices"
  done
done < "$stage/modules"
cp README.md "$stage/files/"
if [[ -f LICENSE ]]; then cp LICENSE "$stage/files/"; fi
archives=()
for target in $targets; do
  export GOOS=${target%/*} GOARCH=${target#*/}
  binary=tfck
  if [[ $GOOS == windows ]]; then binary=tfck.exe; fi
  go build -mod=readonly -trimpath -buildvcs=false -ldflags='-s -w' -o "$stage/files/$binary" ./cmd/tfck
  # Fix metadata for byte-for-byte repeatable archives.
  touch -d '2000-01-01 UTC' "$stage/files/"*
  base=tfck-${GOOS}-${GOARCH}
  if [[ $GOOS == windows ]]; then
    archive=$base.zip
    (cd "$stage/files" && zip -Xq "../$archive" ./*)
  else
    archive=$base.tar.gz
    tar --sort=name --owner=0 --group=0 --numeric-owner --mtime='2000-01-01 UTC' \
      -C "$stage/files" -cf - . | gzip -n > "$stage/$archive"
  fi
  rm "$stage/files/$binary"
  archives+=("$archive")
done
(cd "$stage" && sha256sum "${archives[@]}" > SHA256SUMS)
for file in "${archives[@]}" SHA256SUMS; do mv "$stage/$file" dist/; done
(cd dist && sha256sum --check SHA256SUMS)
