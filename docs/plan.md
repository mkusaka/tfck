# tfck engineering plan

Goal: find configuration errors before planning, without state, credentials or backend initialization. A successful partial check must remain distinguishable from a complete check.

| Stage | Deliverable | Evidence required |
|---|---|---|
| P0 | Go baseline and Terraform 1.15 compatibility inventory | Differential probes, protocol 5 and 6 fixtures |
| P1 | Symbolic and concrete CLI analysis | Unknown elements, validation and redaction tests |
| P2 | Module instances and provider diagnostics | Source mapping and real validation RPCs |
| P3 | Function coverage and JSON configurations | Inventory, aliases and offline fixtures |
| P4 | Machine output and performance | Stable diagnostics, mutation tests and benchmarks |
| P5 | Distribution | Checksums, dependencies, support matrix and release checks |
| P6 | Editor | Overlay, cancellation and incremental equivalence tests |

## Decisions

Use Go for the public HCL, cty and provider ecosystem. Keep the analysis graph independent from both the editor and the provider transport. Reimplement missing semantics from observable behavior and public specifications. Avoid Terraform internal packages. Treat provider execution as an explicit trust decision. Keep values out of the debug protocol.

Build vertical slices across all stages first. Reassess the boundaries after integration. Record unsupported cases and failing gates before considering a release.
