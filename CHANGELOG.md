# Changelog

## Unreleased

- Analyze Terraform modules and provider constraints before planning. Diagnose unknown, nullable and sensitive inputs, projected loop values, validations and redundant fallbacks.
- Inspect symbolic and concrete results through text, versioned JSON, SARIF and a debug trace. Use strict mode to review potential issues separately.
- Check provider lockfile drift before applying versioned catalogs. Enable plugin execution explicitly for trusted providers.
- Provider findings name argument paths and point to nested arguments or block headers. Offline checks no longer reject possibly null assignments to computed-only arguments. Updated messages and ranges can change diagnostic IDs.
- Serve diagnostics, hover, completion, references, definitions and rename over stdio. Overlay open configuration and input files in both HCL and JSON.
- Preview and apply verified Terraform repairs with `tfck fix`. Preview as a source diff or JSON, and opt in to value-preserving rewrites with `--unsafe`.
- Build candidate archives with dependency notices and checksums. See [release verification](docs/release.md) for tested platforms and open gates.
