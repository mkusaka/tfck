#!/usr/bin/env bash
# Run from a clean Linux checkout. Compilation is outside the measured samples.
set -euo pipefail
cd "$(dirname "$0")/.."
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
go build -trimpath -o "$stage/tfck" ./cmd/tfck
python3 - "$stage" <<'PY'
import json
import math
import os
from pathlib import Path
import resource
import subprocess
import sys
import time

if not sys.platform.startswith("linux"):
    raise SystemExit("Linux is required for ru_maxrss in KiB")
stage = Path(sys.argv[1]).resolve()
binary = stage / "tfck"
project = stage / "project"
project.mkdir()
count = 30
os.environ["TFCK_CACHE_DIR"] = str(stage / "cache")
for i in range(100):
    source = "locals {\n" + "".join(
        f"  item{i:02}_{j:02} = {j}\n" for j in range(100)
    ) + "}\n"
    (project / f"part{i:02}.tf").write_text(source, encoding="utf-8")


def p95(samples):
    return sorted(samples)[math.ceil(0.95 * len(samples)) - 1]


cold, warm, edits, diagnostics = [], [], [], []
# Each cold run leaves its result to the warm one after it.
for samples, options in [(cold, ["--no-cache"]), (warm, [])] * count:
    start = time.perf_counter()
    result = subprocess.run(
        [binary, project, "--format", "json", *options],
        stdout=subprocess.PIPE, check=True, timeout=30,
    )
    samples.append(1000 * (time.perf_counter() - start))
    if json.loads(result.stdout)["errors"]:
        raise SystemExit("Unexpected diagnostics on fixture")

doc = project / "part00.tf"
uri = doc.as_uri()
server = subprocess.Popen(
    [binary, "lsp"], stdin=subprocess.PIPE, stdout=subprocess.PIPE
)


def send(method, params, request_id=None):
    payload = dict(jsonrpc="2.0", method=method, params=params)
    if request_id is not None:
        payload["id"] = request_id
    body = json.dumps(payload).encode()
    server.stdin.write(f"Content-Length: {len(body)}\r\n\r\n".encode() + body)
    server.stdin.flush()


def receive():
    size = None
    while True:
        line = server.stdout.readline()
        if not line:
            raise SystemExit("LSP closed unexpectedly")
        if line == b"\r\n":
            break
        key, _, value = line.partition(b":")
        if key.lower() == b"content-length":
            size = int(value)
    if size is None:
        raise SystemExit("Missing Content-Length")
    reply = json.loads(server.stdout.read(size))
    if "error" in reply:
        raise SystemExit("LSP request failed")
    return reply


try:
    send("initialize", {"capabilities": {}}, 1)
    receive()
    send("initialized", {})
    send("textDocument/didOpen", {"textDocument": {
        "uri": uri, "text": doc.read_text(), "version": 1,
    }})
    if receive()["params"]["diagnostics"]:
        raise SystemExit("Unexpected initial diagnostics")
    hover = {"textDocument": {"uri": uri}, "position": {"line": 1, "character": 4}}
    send("textDocument/hover", hover, 2)
    receive()  # Warm the immutable file indexes.
    for version in range(2, count + 2):
        start = time.perf_counter()
        send("textDocument/didChange", {
            "textDocument": {"uri": uri, "version": version},
            "contentChanges": [{
                "range": {"start": {"line": 1, "character": 14},
                          "end": {"line": 1, "character": 15}},
                "text": str((version - 1) % 10),
            }],
        })
        send("textDocument/hover", hover, 100 + version)
        for _ in range(2):
            msg = receive()
            elapsed = 1000 * (time.perf_counter() - start)
            if msg.get("id") == 100 + version:
                if "number" not in msg["result"]["contents"]["value"]:
                    raise SystemExit("Incorrect hover type")
                edits.append(elapsed)
            elif msg.get("method") == "textDocument/publishDiagnostics":
                if msg["params"]["version"] != version or msg["params"]["diagnostics"]:
                    raise SystemExit("Stale or unexpected diagnostics")
                diagnostics.append(elapsed)
            else:
                raise SystemExit("Unexpected LSP response")
    send("shutdown", {}, 999)
    receive()
    send("exit", {})
    if server.wait(timeout=10):
        raise SystemExit("LSP shutdown failed")
finally:
    if server.poll() is None:
        server.kill()
        server.wait()

if len(edits) != count or len(diagnostics) != count:
    raise SystemExit("Missing samples")
peak = resource.getrusage(resource.RUSAGE_CHILDREN).ru_maxrss / 1024
print(json.dumps({
    "declarations": 10000, "samples": count, "cold_p95_ms": p95(cold),
    "warm_p95_ms": p95(warm),
    "edit_hover_p95_ms": p95(edits), "full_diagnostics_p95_ms": p95(diagnostics),
    "peak_mib": peak,
}, sort_keys=True))
if p95(cold) > 3000 or max(p95(edits), p95(diagnostics)) > 100 or peak > 512:
    raise SystemExit("Performance budget exceeded")
PY
