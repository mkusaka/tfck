# Release candidates

The **Release candidate** workflow runs after relevant changes to main. You can also start it manually on a reviewed revision. It runs the Go test suite and cross-compiles tfck for Linux, macOS and Windows on amd64 and arm64. The workflow compares a standalone Linux amd64 archive byte for byte with the Linux archive in the full matrix. It uploads the compressed binaries and SHA256SUMS only after the comparison succeeds. The workflow has read-only repository permissions and publishes no GitHub Release.

On a Linux host with Go, GNU tar, gzip and zip, use a clean checkout.

```sh
bash scripts/release.sh
(cd dist && sha256sum -c SHA256SUMS)
```

Set `TARGETS=linux/amd64` for a single-platform smoke build. The script builds with CGO disabled, trims build paths, omits repository metadata, normalizes archive timestamps, and collects third-party licenses from runtime dependencies across the whole matrix, including replacements. The notices are identical for a single target and the full matrix. Review the notices, source license and redistribution obligations before publication. Checksums detect corruption. They do not authenticate the producer.

## Checks before distribution

- Record the source commit, exact Go version, candidate workflow run and test evidence.
- Run two clean builds with the same toolchain and compare SHA256SUMS.
- Verify the checksum before extracting. Run the CLI and editor smoke tests on each supported platform. Cross-compilation alone does not test execution.
- Inspect binaries, archives and diagnostics for unexpected paths and values.
- Keep previous verified artifacts available for rollback. If a candidate fails, fix the source and rebuild from a new commit.
