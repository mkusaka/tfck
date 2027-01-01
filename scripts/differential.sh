#!/bin/sh
set -eu
export TFCK_TERRAFORM="${TFCK_TERRAFORM:-terraform}"
go test -count=1 -run '^TestTerraform(Differential|Crosscheck|Inputs) ./internal/builtin ./internal/crosscheck
go test -count=1 -run 'Terraform' ./internal/analysis
 ./internal/builtin ./internal/crosscheck
go test -count=1 -run 'Terraform' ./internal/analysis
