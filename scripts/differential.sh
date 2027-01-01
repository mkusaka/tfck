#!/bin/sh
set -eu
export TFCK_TERRAFORM="${TFCK_TERRAFORM:-terraform}"
go test -count=1 -run '^TestTerraform(Differential|Crosscheck)$' ./internal/builtin ./internal/crosscheck
