# Release candidates

The **Release candidate** workflow runs after relevant changes to main. You can also start it manually on a reviewed revision. It uses the same Go 1.27.5 toolchain as CI, runs the Go test suite, and cross-compiles tfck for Linux, macOS and Windows on amd64 and arm64. The workflow compares a standalone Linux amd64 archive byte for byte with the Linux archive in the full matrix. Before uploading the compressed binaries and SHA256SUMS, it extracts the Linux executable and exercises the queue and nullability examples over stdio. After upload, separate jobs download those same archives and exercise the packaged editor on macOS arm64 and Windows amd64. The workflow has read-only repository permissions and publishes no GitHub Release. Check the native jobs before selecting a candidate.

## Download a candidate

1. Sign in to GitHub and open [Release candidate runs](https://github.com/mkusaka/tfck/actions/workflows/release.yml). Choose a successful run for the commit you reviewed.
2. In the run summary, download the `tfck-<full-commit-sha>` artifact under **Artifacts**. Extract the outer ZIP to a new directory. If the artifact has expired, build that commit locally. See [GitHub’s artifact instructions](https://docs.github.com/en/actions/how-tos/manage-workflow-runs/download-workflow-artifacts).
3. In that directory compare the digest for your target archive with its entry in `SHA256SUMS` before opening it. Linux users can run `sha256sum -c SHA256SUMS`. On macOS use `shasum -a 256 -c SHA256SUMS`. On Windows use `Get-FileHash -Algorithm SHA256` on the selected ZIP and compare its hash with the corresponding entry.
4. Extract the archive for your operating system and architecture. Choose `amd64` for x86-64 or `arm64` for ARM64. For example, use `tfck-darwin-arm64.tar.gz` for Apple silicon or `tfck-windows-amd64.zip` for x86-64 Windows.
5. Run `./tfck --help` or `.\tfck.exe --help` in the extracted directory. To install, place the executable in a directory already on your PATH.

## Build from source

On a Linux host with Go, GNU tar, gzip, zip and Python 3, use a clean checkout.

```sh
bash scripts/release.sh
(cd dist && sha256sum -c SHA256SUMS)
smoke=$(mktemp -d)
tar -xzf dist/tfck-linux-amd64.tar.gz -C "$smoke"
python3 scripts/lsp_queue.py "$smoke/tfck"
```

With Terraform 1.15.0 on your path, `python3 scripts/nullability.py "$smoke/tfck"` compares the packaged analyzer against Terraform console and validate using local, provider-free fixtures. The comparison includes an intentionally incorrect observation to verify that the test detects unequal values.

To check both JSON contracts on a candidate, run `python3 scripts/schema.py "$smoke/tfck"` with Python packages `jsonschema` 4.18 or newer and `referencing`. The script validates the [debug and explain trace](debug.schema.json) and [diagnostics](diagnostics.schema.json) against local schemas. It compares normal and traced reports, uses symbolic and concrete examples, and verifies rejection of unexpected values and invalid source ranges.

Set `TARGETS=linux/amd64` for a single-platform smoke build. Use a clean output directory. The script disables CGO and Go workspaces, trims build paths, omits repository metadata and normalizes archive timestamps and ownership. For replication, record `go version`, compiler flags, architecture settings and archive tool versions. Checksums detect corruption. They do not authenticate the producer.

## Source and notices

Each archive contains the project [MIT license](../LICENSE), README, executable and `THIRD_PARTY_NOTICES.txt`. The notices include the build toolchain's Go license and patent grant, plus the BSD license and [source provenance](../internal/builtin/flate125/README.md) for the bundled Go 1.25.8 DEFLATE writer.

The script queries production imports of `./cmd/tfck` on all six targets, even for a single-target build. It sorts and deduplicates module identities and uses versioned replacement sources, including `github.com/magodo/terraform-json`. Local replacements stop packaging. For each dependency the script labels and includes the contents of module-root `LICENSE*`, `LICENCE*`, `COPYING*`, `NOTICE*` and `PATENTS*` files. A missing license or an empty matching file fails the build.

To retrieve an exact dependency source, use `go mod download module@version` with the name and version in the notices. Review the module checksums against [go.sum](../go.sum) at the candidate revision and inspect any package-specific redistribution terms before publication. Run `go version -m` on the executable to inspect the target's build settings and linked modules. The notice inventory covers the union of all target dependencies.

## Compatibility and evidence

| Check | Coverage | Remaining verification |
| --- | --- | --- |
| Linux amd64 | Two package builds, checksum verification and an LSP subprocess smoke test | Run against representative modules on the intended runner |
| macOS arm64 and Windows amd64 | Workflow includes native stdio smoke tests on downloaded candidates | Verify both native jobs for the candidate revision |
| Linux arm64, macOS amd64 and Windows arm64 | Workflow builds archives and checksums | Native execution and platform-specific editor behavior |
| Terraform compatibility | CI uses Terraform 1.15.0 for builtins and provider-free nullability checks | Other Terraform versions require separate evidence |
| Provider support | See [provider validation notes](../internal/provider/README.md) for fixtures, protocol versions and limitations | Provider binaries and installed schemas vary by project |

The candidate job runs independently of the main CI, compatibility and proof checks. An uploaded candidate is not a release approval. Review all jobs for the same commit before distributing it. Report reproducible issues in the repository with a minimized synthetic fixture and the affected platform.

## Checks before distribution

- Record the source commit, exact Go version, candidate workflow run and test evidence.
- Run two clean builds with the same toolchain and compare SHA256SUMS.
- Verify the checksum before extracting. Run the CLI and editor smoke tests on each supported platform. Cross-compilation alone does not test execution.
- Inspect binaries, archives and diagnostics for unexpected paths and values.
- Keep previous verified artifacts available for rollback. If a candidate fails, fix the source and rebuild from a new commit.

## Development verification

Two standalone Linux amd64 builds using Go 1.27.5 with `-gcflags=all=-dwarf=false` produced byte-identical archives and checksum manifests. The checksum verified before extraction. The README and project LICENSE matched the checkout byte for byte. Inspection of all six dependency sets confirmed the notices included 35 files from 27 external runtime modules, including the secondary libyaml license, plus the bundled writer attribution. No build workspace prefix appeared in the archived files. An isolated fixture with a local module replacement failed before packaging.

The extracted executable passed both JSON schema checks, the stdio editor tests and the Terraform 1.15.0 nullability differential. These local checks cover one target. The workflow separately compares a standalone build with the full matrix and tests selected native platforms. Record its actual results for the exact commit before shipping.
