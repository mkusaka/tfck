"""Exercise the queue example over real LSP stdio, without provider execution."""
from contextlib import contextmanager
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import threading

ROOT = Path(__file__).resolve().parents[1]
EXAMPLE = ROOT / "examples/queues/main.tf"
PROVIDER = ROOT / "internal/provider/testdata"
CAPABILITIES = {"textDocument": {"publishDiagnostics": {"relatedInformation": True, "dataSupport": True}}}


def protocol_frame(method, params, request_id=None):
    message = {"jsonrpc": "2.0", "method": method, "params": params}
    if request_id is not None:
        message["id"] = request_id
    body = json.dumps(message).encode()
    return f"Content-Length: {len(body)}\r\n\r\n".encode() + body


def exchange(binary, source, target="each.value.seconds", expect="each.value.seconds : number", inputs=()):
    uri = EXAMPLE.as_uri()
    row = next(i for i, line in enumerate(source.splitlines()) if target in line)
    column = source.splitlines()[row].index(target) + len(target) - 1
    options = ("--schema", PROVIDER / "aws-schema.json",
               "--catalog", PROVIDER / "aws-catalog.json", *inputs)
    with session(binary, *options) as (send, receive):
        send("textDocument/didOpen", {
            "textDocument": {"uri": uri, "version": 1, "text": source},
        })
        send("textDocument/hover", {
            "textDocument": {"uri": uri}, "position": {"line": row, "character": column},
        }, 2)
        messages = [receive(), receive()]
        reply = next(m for m in messages if m.get("id") == 2)
        hover = reply["result"]["contents"]["value"]
        params = next(m["params"] for m in messages
                      if m.get("method") == "textDocument/publishDiagnostics")
        assert params["uri"] == uri and params["version"] == 1
        diagnostics = params["diagnostics"]
    assert expect in hover and "private-example" not in hover
    assert diagnostics is not None
    return diagnostics


@contextmanager
def session(binary, *options, watch=False):
    server = subprocess.Popen(
        [binary, "lsp", "--offline", *options], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
    )
    timeout = threading.Timer(60, server.kill)
    timeout.start()

    def send(method, params, request_id=None):
        server.stdin.write(protocol_frame(method, params, request_id))
        server.stdin.flush()

    def receive():
        size = None
        while True:
            header = server.stdout.readline()
            assert header, "Unexpected end of server output"
            if header == b"\r\n":
                break
            key, value = header.split(b":", 1)
            if key.lower() == b"content-length":
                size = int(value)
        assert size is not None
        message = json.loads(server.stdout.read(size))
        assert "error" not in message
        return message

    try:
        capabilities = dict(CAPABILITIES)
        if watch:
            capabilities["workspace"] = {"didChangeWatchedFiles": {"dynamicRegistration": True}}
        send("initialize", {"capabilities": capabilities}, 1)
        assert receive()["id"] == 1
        send("initialized", {})
        if watch:
            registration = receive()
            assert registration["method"] == "client/registerCapability"
            opts = registration["params"]["registrations"][0]["registerOptions"]
            patterns = {w["globPattern"] for w in opts["watchers"]}
            assert {"**/*.tf", "**/*.tf.json", "**/*.tfvars", "**/*.tfvars.json",
                    "**/.terraform.lock.hcl"} <= patterns
        yield send, receive
        send("shutdown", {}, 9)
        while (message := receive()).get("id") != 9:
            assert message["method"] == "textDocument/publishDiagnostics"
        send("exit", {})
        assert server.wait(timeout=5) == 0
        assert not server.stdout.read(), "Unexpected output after shutdown"
    finally:
        timeout.cancel()
        if server.poll() is None:
            server.kill()
            server.wait()
        server.stdin.close()
        server.stdout.close()


def unguarded(diagnostics):
    """Drop quick-fix tokens, which are bound to one process and buffer."""
    for d in diagnostics:
        for key in ("editGuard", "ignoreGuard"):
            d.get("data", {}).pop(key, None)
        if d.get("data") == {}:
            del d["data"]
    return diagnostics


def edit_parity(binary):
    """Compare the same editor process with fresh analysis after every edit."""
    uri = EXAMPLE.as_uri()
    template = """variable "config" {
  type = object({label = optional(string)})
  default = {}
  nullable = FLAG
}
locals {
  original = var.config
  result = try(var.config.label, "fallback")
}
"""
    with session(binary) as (send, receive):
        previous = ""
        for version, flag in enumerate(("true", "false", "true"), 1):
            source = template.replace("FLAG", flag)
            document = {"uri": uri, "version": version}
            if not previous:
                send("textDocument/didOpen", {"textDocument": {**document, "text": source}})
            else:
                col = template.splitlines()[3].index("FLAG")
                send("textDocument/didChange", {
                    "textDocument": document,
                    "contentChanges": [{
                        "range": {"start": {"line": 3, "character": col},
                                  "end": {"line": 3, "character": col + len(previous)}},
                        "text": flag,
                    }],
                })
            previous = flag
            send("textDocument/hover", {
                "textDocument": {"uri": uri},
                "position": {"line": 6, "character": 19},
            }, version + 1)
            messages = [receive(), receive()]
            hover = next(m for m in messages if m.get("id") == version + 1)
            expect = ("explicit null uses the default" if flag == "false"
                      else "explicit null overrides the default")
            assert expect in hover["result"]["contents"]["value"]
            update = next(m["params"] for m in messages
                          if m.get("method") == "textDocument/publishDiagnostics")
            assert update["version"] == version and update["uri"] == uri
            assert unguarded(update["diagnostics"]) == unguarded(exchange(binary, source, "var.config", expect))
            codes = {d["code"] for d in update["diagnostics"]}
            assert ("TFCK_TRY" in codes) == (flag == "false")


def overlay_parity(binary):
    """Exercise independently edited input files and parent/child overlays."""
    with tempfile.TemporaryDirectory(prefix="tfck editor #") as temporary, session(binary) as (send, receive):
        root = Path(temporary).resolve()

        def document(name, version=1):
            return {"uri": (root / name).as_uri(), "version": version}

        def opened(name, text):
            send("textDocument/didOpen", {"textDocument": {**document(name), "text": text}})

        def changed(name, text):
            send("textDocument/didChange", {
                "textDocument": document(name, 2), "contentChanges": [{"text": text}]
            })

        shown = {}

        def settle(**want):
            """Read until each named file has, or lacks, a type error.

            The server does not repeat unchanged diagnostics."""
            def done():
                return all(uri in shown and ("TFCK_TYPE" in shown[uri]) == wrong
                           for uri, wrong in ((document(paths[k])["uri"], v) for k, v in want.items()))
            while not done():
                msg = receive()
                assert msg["method"] == "textDocument/publishDiagnostics"
                shown[msg["params"]["uri"]] = {d["code"] for d in msg["params"]["diagnostics"]}

        config, left, right = "main.tf.json", "dev.tfvars", "prod.tfvars.json"
        paths = {"config": config, "left": left, "right": right, "call": "call.tf"}
        # Disk contents disagree with the editor in all three files.
        (root / config).write_text('{"variable":{"n":{"type":"string"}}}', encoding="utf-8")
        (root / left).write_text('n = 1', encoding="utf-8")
        (root / right).write_text('{"n":"bad"}', encoding="utf-8")
        opened(config, '{"variable":{"n":{"type":"number"}}}')
        settle(config=False)
        opened(left, 'n = "bad"')
        settle(left=True)
        opened(right, '{"n":2}')
        settle(left=True, right=False)
        changed(left, 'n = 1')
        settle(left=False, right=False)
        changed(right, '{"n":"bad"}')
        settle(left=False, right=True)
        changed(config, '{"variable":{"n":{"type":"string"}}}')
        settle(config=False, left=False, right=False)

        child = "child/vars.tf.json"
        (root / "child").mkdir()
        (root / child).write_text('{"variable":{"arg":{"type":"string"}}}', encoding="utf-8")
        opened("call.tf", 'module "test" {\n  source = "./child"\n  arg = "bad"\n}')
        settle(call=False)
        opened(child, '{"variable":{"arg":{"type":"number"}}}')
        settle(call=True)
        send("textDocument/didClose", {"textDocument": document(child)})
        settle(call=False)


def lock_parity(binary):
    """A root pin can disable stale rules without changing module symbols."""
    with tempfile.TemporaryDirectory(prefix="tfck locks #") as temporary:
        root = Path(temporary).resolve()
        config = (root / "main.tf").as_uri()
        lock = root / ".terraform.lock.hcl"
        selected = 'provider "registry.terraform.io/hashicorp/aws" { version = "4.67.0" }'
        drift = selected.replace("4.67.0", "5.0.0")
        manifest = PROVIDER / "aws-manifest.json"
        catalog = root / "catalog.json"
        catalog.write_bytes(subprocess.check_output([binary, "catalog", manifest], timeout=10))
        options = ["--schema", PROVIDER / "aws-schema.json", "--catalog", catalog]
        with session(binary, *options, watch=True) as (send, receive):
            shown = set()

            def expect(*codes):
                # Unchanged diagnostics are not sent again.
                while shown != set(codes):
                    report = receive()["params"]
                    if report["uri"] == config:
                        shown.clear()
                        shown.update(d["code"] for d in report["diagnostics"])
                    else:
                        assert not report["diagnostics"]

            def watched(kind):
                send("workspace/didChangeWatchedFiles",
                     {"changes": [{"uri": lock.as_uri(), "type": kind}]})

            source = 'resource "aws_sqs_queue" "example" { delay_seconds = 999 }'
            send("textDocument/didOpen", {"textDocument": {
                "uri": config, "version": 1, "text": source}})
            expect("TFCK-V007")
            lock.write_text(drift, encoding="utf-8")
            watched(1)
            expect("TFCK-V011")
            send("textDocument/didOpen", {"textDocument": {
                "uri": lock.as_uri(), "version": 1, "text": selected}})
            expect("TFCK-V007")
            watched(2)
            expect("TFCK-V007")
            send("textDocument/didChange", {
                "textDocument": {"uri": lock.as_uri(), "version": 2},
                "contentChanges": [{"text": drift}]})
            expect("TFCK-V011")
            lock.write_text(selected, encoding="utf-8")
            send("textDocument/didClose", {"textDocument": {"uri": lock.as_uri()}})
            expect("TFCK-V007")
            lock.write_text(drift, encoding="utf-8")
            watched(2)
            expect("TFCK-V011")
            backup = lock.with_name("lock.backup")
            lock.rename(backup)
            send("workspace/didRenameFiles",
                 {"files": [{"oldUri": lock.as_uri(), "newUri": backup.as_uri()}]})
            expect("TFCK-V007")
            backup.rename(lock)
            send("workspace/didRenameFiles",
                 {"files": [{"oldUri": backup.as_uri(), "newUri": lock.as_uri()}]})
            expect("TFCK-V011")
            lock.unlink()
            watched(3)
            expect("TFCK-V007")
            rules = root / ".tfck.hcl"
            rules.write_text('rules { TFCK-V007 = "off" }', encoding="utf-8")
            send("workspace/didChangeWatchedFiles", {"changes": [{"uri": rules.as_uri(), "type": 1}]})
            expect()


def main(binary):
    source = EXAMPLE.read_text(encoding="utf-8")
    warnings = [d for d in exchange(binary, source) if d["code"] == "TFCK_RANGE"]
    assert len(warnings) == 1 and warnings[0]["severity"] == 2
    assert warnings[0]["range"]["start"]["line"] == next(
        i for i, line in enumerate(source.splitlines()) if "1200" in line
    )
    assert warnings[0]["data"]["certainty"] == "possible"
    assert len(warnings[0]["data"]["id"]) == 24
    concrete = exchange(binary, source, inputs=("--var-file", "sample.inputs"))
    violations = [d for d in concrete if d["code"] == "TFCK-V007"]
    assert len(violations) == 1 and violations[0]["severity"] == 1
    violation = violations[0]
    metadata = violation["data"]
    assert metadata["certainty"] == "definite" and metadata["relocated"]
    assert metadata["address"] == "aws_sqs_queue.this"
    row = next(i for i, line in enumerate(source.splitlines()) if "delay_seconds" in line)
    assert violation["range"]["start"]["line"] == row
    original, projection = violation["relatedInformation"]
    assert original["location"]["uri"] == EXAMPLE.with_name("sample.inputs").as_uri()
    assert original["location"]["range"]["start"] == {"line": 2, "character": 21}
    assert projection["location"]["uri"] == EXAMPLE.as_uri()
    assert projection["location"]["range"]["start"]["line"] == 8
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
    edit_parity(binary)
    overlay_parity(binary)
    lock_parity(binary)
    print("Queue projection, nullable fallbacks, JSON, input, child and lock overlays passed")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as temporary:
        if len(sys.argv) == 2:
            executable = Path(sys.argv[1]).resolve()
        else:
            executable = Path(temporary) / ("tfck.exe" if sys.platform == "win32" else "tfck")
            subprocess.run(["go", "build", "-o", executable, "./cmd/tfck"],
                           cwd=ROOT, check=True, timeout=300)
        main(executable)
