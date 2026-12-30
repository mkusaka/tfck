"""Exercise the queue example over real LSP stdio, without provider execution."""
import json
from pathlib import Path
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]
EXAMPLE = ROOT / "examples/queues/main.tf"
PROVIDER = ROOT / "internal/provider/testdata"


def protocol_frame(method, params, request_id=None):
    message = {"jsonrpc": "2.0", "method": method, "params": params}
    if request_id is not None:
        message["id"] = request_id
    body = json.dumps(message).encode()
    return f"Content-Length: {len(body)}\r\n\r\n".encode() + body


def exchange(binary, source, target="each.value.seconds", expect="each.value.seconds : number"):
    uri = EXAMPLE.as_uri()
    row = next(i for i, line in enumerate(source.splitlines()) if target in line)
    column = source.splitlines()[row].index(target) + len(target) - 1
    frames = [
        protocol_frame("initialize", {"capabilities": {}}, 1),
        protocol_frame("initialized", {}),
        protocol_frame("textDocument/didOpen", {
            "textDocument": {"uri": uri, "version": 1, "text": source},
        }),
        protocol_frame("textDocument/hover", {
            "textDocument": {"uri": uri}, "position": {"line": row, "character": column},
        }, 2),
        protocol_frame("shutdown", {}, 3),
        protocol_frame("exit", {}),
    ]
    result = subprocess.run(
        [binary, "lsp", "--offline", "--schema", PROVIDER / "aws-schema.json",
         "--catalog", PROVIDER / "aws-catalog.json"],
        input=b"".join(frames), stdout=subprocess.PIPE, timeout=20, check=True,
    )
    data = result.stdout
    diagnostics, hover = None, None
    while data:
        header, data = data.split(b"\r\n\r\n", 1)
        size = int(header.split(b":", 1)[1])
        reply, data = json.loads(data[:size]), data[size:]
        assert "error" not in reply
        if reply.get("id") == 2:
            hover = reply["result"]["contents"]["value"]
        if reply.get("method") == "textDocument/publishDiagnostics":
            params = reply["params"]
            assert params["uri"] == uri and params["version"] == 1
            diagnostics = params["diagnostics"]
    assert expect in hover and "private-example" not in hover
    assert diagnostics is not None
    return diagnostics


def main(binary):
    source = EXAMPLE.read_text(encoding="utf-8")
    warnings = [d for d in exchange(binary, source) if d["code"] == "TFCK_RANGE"]
    assert len(warnings) == 1 and warnings[0]["severity"] == 2
    assert warnings[0]["range"]["start"]["line"] == next(
        i for i, line in enumerate(source.splitlines()) if "1200" in line
    )
    corrected = source.replace("1200", "900")
    assert not any(d["code"] == "TFCK_RANGE" for d in exchange(binary, corrected))
    assert EXAMPLE.read_text(encoding="utf-8") == source
    fixture = """
variable "fallback" {
  type = string
  nullable = false
  default = "private-example"
}
variable "options" {
  type = object({ description = optional(string), enabled = optional(bool, true) })
  nullable = false
  default = {}
}
locals {
  message = try(var.fallback, "unused")
  description = var.options.description
  enabled = var.options.enabled
}
"""
    diagnostics = exchange(binary, fixture, "var.fallback", "explicit null uses the default")
    assert {"TFCK_TRY", "TFCK_DEFAULT_NON_NULL"} <= {d["code"] for d in diagnostics}
    exchange(binary, fixture, "var.options.description", "optional, nullable")
    exchange(binary, fixture, "var.options.enabled", "missing or null uses the default")
    print("Queue projection, unsaved correction, dead fallback and nullability hints passed")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as temporary:
        if len(sys.argv) == 2:
            executable = Path(sys.argv[1]).resolve()
        else:
            executable = Path(temporary) / "tfck"
            subprocess.run(["go", "build", "-o", executable, "./cmd/tfck"], cwd=ROOT, check=True)
        main(executable)
