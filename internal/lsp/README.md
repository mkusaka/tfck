# Editor protocol and cache boundaries

Start `tfck lsp` over stdio. Protocol messages use JSON-RPC and UTF-16 character positions. Diagnostics are static by default. Each open file belongs to the module in its own directory. A module overlays open buffers on sibling `.tf` and `.tf.json` files, reloads closed files on save or watcher notifications and clears diagnostics on close. The server registers watchers for both configuration formats, both input formats and the root `.terraform.lock.hcl` when the client supports dynamic registration. Lock edits update provider pins without contributing Terraform declarations to the module index.

Editor requests support hover, completion, document symbols, definitions, references, prepareRename, rename and diagnostic quick fixes. Rename covers declarations, direct traversal references inside a module and keys in open variable files. Edits require matching raw source spans. Dynamic keys, external call sites and provider schemas remain outside the rename scope. Type hints cover declarations, local aliases, typed variables and `each` on maps, homogeneous objects and sets. Heterogeneous object values degrade to dynamic. The editor returns type names without evaluating file functions or displaying literal values. Protocol locations and edits use file URIs as required by LSP. Keep protocol traces private.

## Optional provider validation

Use `tfck lsp --provider-validation rpc` **only in trusted workspaces**. It executes third-party provider code with your permissions. Repeat `--provider-bin [ADDRESS=]FILE` to start explicitly trusted binaries once, in the background at server startup. Without an explicit address, tfck resolves recognizable binary names separately for each analyzed configuration, including open overlays. Otherwise the server discovers verified, locally installed providers for each module directory on its first provider pass. It reuses them for the session and replaces them when the on-disk `.terraform.lock.hcl` changes. Unsaved lock edits affect static catalog pins, not which executables run. Retired providers close after their in-flight analyses return. If an installation is repaired without changing the lockfile, restart the server to retry discovery.

Static diagnostics arrive first. Provider startup and validation do not block static diagnostics, hover or completion. The provider pass runs after open, save, or 350 ms of edit inactivity. It can replace the diagnostic set for the same version; identical results are not sent again, and superseded passes cannot publish. If a provider cannot start, the server logs a fixed reason once, with a verified provider address when known. It never logs filesystem paths or raw startup errors and continues with static diagnostics and any available providers. Shutdown, exit, EOF and interruption stop the managed provider processes. See [provider validation limits](../provider/README.md#optional-rpc).

## Editor support matrix

| Area | Implemented behavior | Fallback and limitations |
| --- | --- | --- |
| Transport | JSON-RPC over stdio, UTF-16 positions, full and ranged changes, versioned diagnostics | Local `.tf`, `.tf.json`, `.tfvars` and `.tfvars.json` documents with file URIs. No virtual documents or remote URI schemes |
| Modules | Each directory has independent open buffers. Sibling files load from disk. Dynamic watcher registration covers create, edit, rename and deletion notifications | Clients without dynamic watchers refresh on save or reopen. Configuration edits recheck open roots, including callers of shared modules outside the root. Child input files remain scoped to their own directory |
| Hover | Variable and local types, variable null policy, direct optional object attributes, representative `each.key` and `each.value` types | Complex indexing, provider results, branch-dependent validation facts and heterogeneous values may return dynamic or no hint |
| Completion | Builtins, declaration names, nested object fields and `each` attributes, with direct variable contract details | Best effort during incomplete edits. No provider argument completion or automatic schema download |
| Navigation and rename | Direct declaration and traversal references within a module, collision checks, workspace edits | Dynamic keys, external consumers, escaped JSON offsets without source matches and state addresses are excluded. Review edits before applying |
| Quick fixes | `textDocument/codeAction` offers `quickfix` identifier replacements and honors `context.only`. A single fix is preferred | Requires diagnostic data from the current open buffer and an unambiguous native HCL range. No fixes for JSON or relocated diagnostics |
| Fallback diagnostics | CLI rules for `try`, `can`, `coalesce`, and nullable inputs run on every settled revision | The short hover description covers declared inputs. It does not reproduce every checker proof or print default values |
| Cancellation | Requests accept `$/cancelRequest`. Superseded diagnostics are canceled and checked before publication | Cancellation is cooperative. A parse or builtin call already running may finish first |
| Output | Diagnostics show the original message followed by short Expected, Actual, Suggestion and Provider message lines when available. The code remains a separate field, and data retains the diagnostic details | Deferred checks appear as information. Diagnostics without an open primary or related range remain available through the CLI |

Hover and completion do not expose object keys inferred from marked values. Outgoing byte ranges are clamped to the buffer and snap back to a UTF-8 character boundary. An incoming change that splits a UTF-16 surrogate pair is rejected.

The end-to-end editor check changes `nullable` from true to false and back in one process. It compares each diagnostic set with a fresh process and verifies that a `try` fallback for an optional attribute becomes unreachable only while the parent is non-nullable.

### Diagnostic quick fixes

A structured suggestion such as `name` can offer **Replace with name**. The edit changes just the identifier, keeping the dot or object-key quotes. A whole traversal targets its final attribute unless `TFCK_REFERENCE` identifies a missing declaration earlier in the traversal. The server reparses the open file and skips stale diagnostics, conflicting replacements and files with syntax errors. Clients must pass back the published diagnostic data with the request.

Clients that support `workspaceEdit.documentChanges` receive an edit tied to the document version. Other clients receive plain `changes`, which cannot enforce the version when the client applies the edit.

The CLI shares the native identifier locator. Use `tfck fix` for batch edits that are verified by analyzing the patched module. The editor still offers individual, version-guarded replacements. Opt-in `--unsafe` rewrites are CLI-only: the action handler sees one buffer and the published suggestion, not the analyzer's proof data or a workspace snapshot for rechecking all affected files and call sites.

### Related diagnostic locations

For a local module outside the analysis root, tfck publishes to its source URI if it is inside a workspace folder, using the unsaved buffer if open. Outside all workspace folders, tfck anchors the finding to an open related range or the module call in the analysis root. Other unopened files keep the existing fallback to an open related range. The diagnostic keeps its CLI ID and carries `data.relocated = true`. For clients supporting related information, the first link points back to the original input when its source is available under the module root. Further links identify the related expressions. Explicit input files outside the module and symlinked inputs do not receive file links. Related locations use the same UTF-16 conversion as the main range.

For example, with the queue schema, catalog and `--var-file sample.inputs`, a delay beyond the allowed range is shown on the resource assignment. The editor links back to the failing input and the local projection. The custom extension in this example is read from disk.

## Input previews and file operations

An opened `.tfvars` or `.tfvars.json` document overrides its on-disk contents. The selected CLI mode and explicit variable files determine diagnostics for configuration files. Each unselected environment file receives its own concrete preview, restricted to diagnostics on that input. Terraform automatic inputs share the usual precedence order. Opening development and production inputs together does not make one override the other. Hover on an assignment key shows the declared type and nullability. Go to definition links the key to its variable declaration.

Explicit file renames move editor buffers and clear stale diagnostics. Explicit deletions retire the buffer. Watcher events refresh disk data while preserving unsaved buffers. Closing a module source drops its overlay and rechecks open callers against disk. Parent diagnostics can reference shared configurations without merging their declarations into parent completion or rename.

The stdio suite opens documents whose disk contents disagree with their buffers. It edits both input formats, changes a JSON variable type, and checks that closing a child restores the parent call diagnostics. Unit tests compare fresh and edited snapshots across file renames and deletes. Position fuzzing checks that symbols point at their raw source spelling. The packaged smoke test also changes, renames and deletes a lockfile under a directory with URI-escaped characters. Its sessions have a 60-second watchdog. Native Windows and macOS execution is verified by the release workflow when those jobs run.

## Architecture review

An editor that needs diagnostics waits for the matching document version before sending shutdown. Shutdown cancels background analysis before acknowledging the request. Exit, transport disconnection and interruption stop outstanding work. A partial frame cannot block an interrupted server.

A fresh analysis is the correctness reference for diagnostics. The server serializes static analyzer calls and cancels superseded revisions. Provider passes run separately against the same overlays. Protocol reads and interactive requests stay independent of the analyzer. Editor queries use immutable source revisions. A document records line starts once, and each parse depends only on that document. Editing one buffer preserves other indexes. A directory refresh discards the old index cache to invalidate deleted or renamed files. Existing requests keep their original snapshot. Type evaluation uses a request-local cache, with a dynamic placeholder to break cycles.

The query package tracks dependencies through the read callback and records separate changed and verified revisions. Equal results retain their earlier change stamp, avoiding downstream recomputation. The design trades a shallow cache copy on input edits for independent snapshots without retaining an unbounded chain of previous revisions. Cache hits bypass cycle tracking. A full incremental analyzer would also need explicit dependencies for schema changes, module loads and filesystem functions.

## Performance checks

Run `bash scripts/performance.sh` on Linux. The synthetic module has 100 files of 100 independent locals. Thirty cold processes include JSON output. Thirty single-character edits use one warmed server. The interactive measurement ends at the hover reply. The script records full diagnostics latency separately, waits for each revision and checks both the returned type and the absence of errors. The nearest-rank p95 limits are 3 seconds for a cold CLI and 100 ms each for edit to hover and edit to full diagnostics, including the 15 ms debounce. The peak child RSS limit is 512 MiB. These numbers exclude compilation and provider RPC. Measure real projects, transitive invalidation and provider startup separately before release.

Run `go test -bench . -benchmem ./internal/lsp ./internal/query` for in-process costs. The test suite compares edited and fresh completion results, checks cancellation, exercises cross-file edits, and verifies Unicode position round trips.

## Go 1.27.5 verification

The latest Linux amd64 run used two Go workers and 30 samples per measurement on 10,000 synthetic declarations. It passed all four scripted limits, including full diagnostics with debounce.

| Measurement | Observed |
| --- | ---: |
| Cold CLI p95 | 948.2 ms |
| Edit to hover p95 | 23.3 ms |
| Edit to full diagnostics p95 | 51.8 ms |
| Peak child RSS | 42.4 MiB |

An earlier run with JSON and input overlays enabled passed the original three budgets. Its cold p95 was 1282 ms, edit-to-hover p95 was 20.1 ms, full diagnostics p95 was 220.1 ms and peak child RSS was 44.8 MiB. This exposed a gap in the original budget. Full diagnostics now have their own 100 ms limit.

Profiling showed that reading a module accounted for 75% of allocations on a mix of literal declarations and alias chains. The analyzer now allocates mutable declarations together, visits native attributes directly, and retains immutable literal bindings alongside the syntax tree. References, changing inputs, provider pins and trace nodes are evaluated for each revision. The synthetic budget tracks regressions on a controlled workload. Real projects may take longer.

Run `go test -run '^$' -bench BenchmarkEditorDiagnostics -benchmem ./internal/analysis` to measure repeated analysis of independent declarations and alias chains without protocol overhead. The parity tests compare cached and fresh reports across a deterministic sequence of module changes, input edits, aliases, cycles and provider pin changes.

The measurements below document earlier experiments. Host load and toolchain changes affect these results.

## Development measurements

On a shared Linux amd64 worker with Go 1.25.6, an initial single-worker run reached 3355 ms cold p95 and 164 ms edit-to-hover p95. That version cached the aggregate symbol table for a source revision, reused immutable builtin functions, and waited 30 ms before analyzing edits so a burst of typing can cancel older work.

A second 30-sample run with two Go workers measured 2255 ms cold p95, 32 ms edit-to-hover p95 and 40.3 MiB peak RSS. Full diagnostics took 1498 ms p95 before the analyzer syntax cache was connected. Changing CPU allocation and shared host load prevent attributing these differences to code changes alone. Repeat on the reference CI runner and real modules for release decisions.

A separate one-worker in-process benchmark with 100 files measured 142 microseconds per edit. Verified query hits allocated zero bytes and took about 79 ns per lookup.

The subsequent syntax-cache run exposed a remaining cost in rebuilding a whole-module declaration map on each edit. File indexes now retain their own declaration maps. The module query links these immutable indexes, and an individual hover looks up only the requested names. With two workers, the next 30-sample run measured 1051 ms cold p95, 23.8 ms edit-to-hover p95, 208 ms full diagnostics p95 and 43 MiB peak RSS. That run exceeded 100 ms for full diagnostics.

## Nulls, optional attributes and fallback diagnostics

Hover and completion details describe variable contracts independently of their display type. For a variable with a non-null default, `nullable = false` makes an explicit null select the default. A nullable variable accepts an explicit null even when its default is non-null. For object members, `optional(T)` without a non-null default allows a null result. With `optional(T, default)` and a non-null default, both omission and explicit null select that default when the parent object exists. Nullability of the parent remains independent. Hints do not print default values.

A successful `try` argument can return null. In that case the later arguments are unused. Run `python3 scripts/lsp_queue.py` for real stdio diagnostics and hover checks. Run `python3 scripts/nullability.py` with Terraform on PATH or set `TFCK_TERRAFORM` to compare the concrete behavior with Terraform console and validate on isolated, provider-free inputs.
