# Editor protocol and cache boundaries

Start `tfck lsp` over stdio. Protocol messages use JSON-RPC and UTF-16 character positions. The CLI analyzer runs in static mode. Each open file belongs to the module in its own directory. A module overlays open buffers on sibling native `.tf` files, reloads closed files on save or watcher notifications and clears diagnostics on close. The server registers `**/*.tf` watchers when the client supports dynamic registration.

Editor requests support hover, completion, document symbols, definitions, references, prepareRename and rename. Rename covers declarations and direct traversal references inside a module. It does not rewrite dynamic string keys, external call sites, provider schemas or JSON configuration. Type hints cover declarations, local aliases, typed variables and `each` on maps, homogeneous objects and sets. Heterogeneous object values degrade to dynamic. The editor returns type names without evaluating file functions or displaying literal values. Protocol locations and edits use file URIs as required by LSP. Keep protocol traces private.

## Architecture review

A fresh analysis is the correctness reference for diagnostics. The server serializes analyzer calls and cancels superseded revisions. Protocol reads and interactive requests stay independent of the analyzer. Editor queries use immutable source revisions. A document records line starts once, and each parse depends only on that document. Editing one buffer preserves other indexes. A directory refresh discards the old index cache to invalidate deleted or renamed files. Existing requests keep their original snapshot. Type evaluation uses a request-local cache, with a dynamic placeholder to break cycles.

The query package tracks dependencies through the read callback and records separate changed and verified revisions. Equal results retain their earlier change stamp, avoiding downstream recomputation. The design trades a shallow cache copy on input edits for independent snapshots without retaining an unbounded chain of previous revisions. Cache hits bypass cycle tracking. A full incremental analyzer would also need explicit dependencies for schema changes, module loads and filesystem functions.

## Performance checks

Run `bash scripts/performance.sh` on Linux. The synthetic module has 100 files of 100 independent locals. Thirty cold processes include JSON output. Thirty single-character edits use one warmed server. The interactive measurement ends at the hover reply. The script records full diagnostics latency separately, waits for each revision and checks both the returned type and the absence of errors. The nearest-rank p95 limits are 3 seconds for a cold CLI and 100 ms for edit to hover. The peak child RSS limit is 512 MiB. These numbers exclude compilation and provider RPC. Measure real projects, transitive invalidation and provider startup separately before release.

Run `go test -bench . -benchmem ./internal/lsp ./internal/query` for in-process costs. The test suite compares edited and fresh completion results, checks cancellation, exercises cross-file edits, and verifies Unicode position round trips.
