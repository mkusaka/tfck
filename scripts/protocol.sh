#!/usr/bin/env bash
# Generate the clients of the provider protocol. The definitions are copies of
# those in the version of terraform-plugin-go that go.mod names.
set -euo pipefail
cd "$(dirname "$0")/.."
source=$(go list -m -f '{{.Dir}}' github.com/hashicorp/terraform-plugin-go)
bin=$(mktemp -d)
trap 'rm -rf "$bin"' EXIT
GOBIN=$bin go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
GOBIN=$bin go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2
for v in 5 6; do
    name=tfplugin$v
    install -m 644 "$source/tfprotov$v/internal/$name/$name.proto" "internal/provider/$name/$name.proto"
    package=M$name.proto=github.com/mkusaka/tfck/internal/provider/$name
    PATH=$bin:$PATH protoc -I "internal/provider/$name" \
        --go_out="internal/provider/$name" --go_opt=paths=source_relative --go_opt="$package" \
        --go-grpc_out="internal/provider/$name" --go-grpc_opt=paths=source_relative --go-grpc_opt="$package" \
        "$name.proto"
done
