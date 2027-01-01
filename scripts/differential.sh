#!/bin/sh
set -eu
export TFCK_TERRAFORM="${TFCK_TERRAFORM:-terraform}"
go test -count=1 -run '^TestTerraformDifferential$' ./internal/builtin
