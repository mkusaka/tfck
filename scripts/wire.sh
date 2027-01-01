#!/usr/bin/env bash
# Optional gRPC check for environments without provider plugin sockets.
set -euo pipefail
: "${LOCAL_PROVIDER_SOURCE:?Set LOCAL_PROVIDER_SOURCE to a trusted local provider source tree}"
source_root=$(cd "$LOCAL_PROVIDER_SOURCE" && pwd -P)
cd "$(dirname "$0")/../internal/provider"
root=$(pwd -P)
scratch=$(mktemp -d)
scratch=$(cd "$scratch" && pwd -P)
trap 'rm -rf "$scratch"' EXIT

case "${1:-framework}" in
    framework)
        server=server.go
        tests='^TestPipe$'
        ;;
    sdk)
        server=sdk_server.go
        tests='^TestPipe$/^5$'
        # The 2021 SDK release has a pre-module-pruning vendor manifest.
        # Resolve only its vendored dependencies under the original import path.
        package="$scratch/src/github.com/terraform-providers/terraform-provider-local"
        mkdir -p "$(dirname "$package")"
        ln -s "$source_root" "$package"
        source_root=$package
        ;;
    *) exit 2 ;;
esac

# The Go overlay substitutes only the executable entry point in the upstream
# checkout. Keep both dependency graphs and all binaries in the scratch area.
python3 - "$source_root" "$root" "$scratch" "$server" <<'PY'
import json
from pathlib import Path
import sys

source, root, scratch = map(Path, sys.argv[1:4])
if not (source / "main.go").is_file():
    raise SystemExit("Missing provider entry point")
for name, target, replacement in (
    ("server", source / "main.go", sys.argv[4]),
    ("client", root / "protocol_test.go", "client_test.go"),
):
    overlay = {"Replace": {str(target): str(root / "testdata" / "wire" / replacement)}}
    (scratch / (name + ".json")).write_text(json.dumps(overlay))
PY

export GOWORK=off
for name in server client; do
    cp ../../go.mod "$scratch/$name.mod"
    cp ../../go.sum "$scratch/$name.sum"
done
if [[ "$server" == sdk_server.go ]]; then
    (
        cd "$source_root"
        GOPATH="$scratch" GO111MODULE=off go build -buildvcs=false -overlay "$scratch/server.json" -o "$scratch/provider" .
    )
else
    cat testdata/wire/framework.sum >> "$scratch/server.sum"
    go mod edit -module=github.com/terraform-providers/terraform-provider-local \
        -require=github.com/hashicorp/terraform-plugin-framework@v1.16.1 \
        -require=github.com/hashicorp/terraform-plugin-framework-validators@v0.17.0 "$scratch/server.mod"
    (
        cd "$source_root"
        go build -mod=readonly -modfile "$scratch/server.mod" -buildvcs=false -overlay "$scratch/server.json" -o "$scratch/provider" .
    )
fi
TFCK_PIPE_SERVER="$scratch/provider" go test -mod=readonly -modfile "$scratch/client.mod" \
    -overlay "$scratch/client.json" -count=1 -run "$tests" -v .
