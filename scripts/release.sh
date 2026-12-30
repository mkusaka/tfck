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
export CGO_ENABLED=0 GOWORK=off
unset TAR_OPTIONS GZIP ZIPOPT
shopt -s nullglob
export TZ=UTC LC_ALL=C
notices="$stage/files/THIRD_PARTY_NOTICES.txt"
for target in $targets; do
  if [[ " $platforms " != *" $target "* ]]; then
    echo 'Unknown release target' >&2
    exit 1
  fi
done
# Resolve the production imports for the entire matrix so that a standalone
# build has the same notices as a full release. Only versioned module names
# can reach the archive. Local replacement paths never enter the manifest.
module_format='{{with .Module}}{{if not .Main}}{{with .Replace}}{{if .Version}}{{.Path}} {{.Version}} {{.Dir}}{{else}}LOCAL_REPLACEMENT{{end}}{{else}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}{{end}}'
for target in $platforms; do
  GOOS=${target%/*} GOARCH=${target#*/} go list -buildvcs=false -mod=readonly -deps -f "$module_format" ./cmd/tfck
done | sort -u > "$stage/modules"

# Emit stable labels and preserve original file contents, including secondary
# licenses such as LICENSE.libyaml and notices without a trailing newline.
write_notices() {
  local module version folder file goroot
  local -a licenses
  goroot=$(go env GOROOT)
  printf 'Go standard library and runtime (%s)\n\n' "$(go env GOVERSION)"
  cat "$goroot/LICENSE" "$goroot/PATENTS"
  printf '\nGo 1.25.8 DEFLATE writer (compatibility implementation)\n'
  printf 'https://github.com/golang/go/tree/go1.25.8/src/compress/flate\n\n'
  cat internal/builtin/flate125/LICENSE
  printf '\nModule sources can be retrieved with go mod download module@version.\n'
  while read -r module version folder; do
    [[ -n "$module" ]] || continue
    if [[ -z "$version" || ! -d "$folder" ]]; then
      echo 'Release dependencies must be versioned modules' >&2
      exit 1
    fi
    licenses=("$folder"/LICENSE* "$folder"/LICENCE* "$folder"/COPYING*)
    if (( ${#licenses[@]} == 0 )); then
      echo "Missing license for $module" >&2
      exit 1
    fi
    printf '\n%s %s\n' "$module" "$version"
    for file in "${licenses[@]}" "$folder"/NOTICE* "$folder"/PATENTS*; do
      if [[ ! -f "$file" || ! -s "$file" ]]; then
        echo "Invalid license or notice for $module" >&2
        exit 1
      fi
      printf '\n--- %s ---\n' "${file##*/}"
      cat "$file"
      printf '\n'
    done
  done < "$stage/modules"
}
write_notices > "$notices"
install -m 0644 README.md LICENSE "$stage/files/"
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
(cd "$stage" && sha256sum "${archives[@]}" | sort -k2 > SHA256SUMS)
for file in "${archives[@]}" SHA256SUMS; do mv "$stage/$file" dist/; done
(cd dist && sha256sum --check SHA256SUMS)
