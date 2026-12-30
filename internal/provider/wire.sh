#!/usr/bin/env bash
# Optional gRPC check for environments without provider plugin sockets.
set -euo pipefail
: "${LOCAL_PROVIDER_SOURCE:?Set LOCAL_PROVIDER_SOURCE to a trusted local provider 2.5.3 source tree}"
source_root=$(cd "$LOCAL_PROVIDER_SOURCE" && pwd -P)
cd "$(dirname "$0")"
root=$(pwd -P)
scratch=$(mktemp -d)
scratch=$(cd "$scratch" && pwd -P)
trap 'rm -rf "$scratch"' EXIT

# The Go overlay substitutes only the executable entry point in the upstream
# checkout. Keep both dependency graphs and all binaries in the scratch area.
python3 - "$source_root" "$root" "$scratch" <<'PY'
import json
from pathlib import Path
import sys

source, root, scratch = map(Path, sys.argv[1:])
if not (source / "main.go").is_file():
    raise SystemExit("Missing provider entry point")
for name, target, replacement in (
    ("server", source / "main.go", "server.go"),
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
cat testdata/wire/framework.sum >> "$scratch/server.sum"
go mod edit -module=github.com/terraform-providers/terraform-provider-local \
    -require=github.com/hashicorp/terraform-plugin-framework@v1.16.1 \
    -require=github.com/hashicorp/terraform-plugin-framework-validators@v0.17.0 "$scratch/server.mod"
(
    cd "$source_root"
    go build -mod=readonly -modfile "$scratch/server.mod" -buildvcs=false -overlay "$scratch/server.json" -o "$scratch/provider" .
)
TFCK_PIPE_SERVER="$scratch/provider" go test -mod=readonly -modfile "$scratch/client.mod" \
    -overlay "$scratch/client.json" -count=1 -run '^TestPipe$' -v .
