# Changelog

## Unreleased

- Report as deferred only what was not checked. Unknown counts, keys and dynamic blocks are analyzed through a typed representative, and an error in it is an error with possible certainty.
- Discover installed providers with `--provider-validation rpc`, verify them against the lockfile, run several at once and select them by source address. The language server supports the same option.
- Warn when a variable validation permits a value that the live provider rejects, without a catalog.
- Show expected and actual values, suggestions and the provider's explanation in findings. Sensitive, ephemeral and write-only values stay hidden, together with any provider text that could quote them.
- Find misspelled attributes hidden by `try`, `can` and `lookup`, implicit conversions, and instance keys that are only known after apply.
- Analyze Terraform modules and provider constraints before planning. Diagnose unknown, nullable and sensitive inputs, projected loop values, validations and redundant fallbacks.
- Inspect symbolic and concrete results through text, versioned JSON, SARIF and a debug trace. Use strict mode to review potential issues separately.
- Check provider lockfile drift before applying versioned catalogs. Enable plugin execution explicitly for trusted providers.
- Provider findings name argument paths and point to nested arguments or block headers. Offline checks no longer reject possibly null assignments to computed-only arguments. Updated messages and ranges can change diagnostic IDs.
- Serve diagnostics, hover, completion, references, definitions and rename over stdio. Overlay open configuration and input files in both HCL and JSON.
- Preview and apply verified Terraform repairs with `tfck fix`. Preview as a source diff or JSON, and opt in to value-preserving rewrites with `--unsafe`.
- Build candidate archives with dependency notices and checksums. See [release verification](docs/release.md) for tested platforms and open gates.
