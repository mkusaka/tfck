"""Validate live CLI examples against both local JSON Schema contracts."""
import argparse
import copy
import json
from pathlib import Path
import subprocess
import tempfile

from jsonschema import Draft202012Validator
from referencing import Registry, Resource

ROOT = Path(__file__).resolve().parents[1]


def contracts():
    schemas = {}
    registry = Registry()
    for name in ("diagnostics", "debug"):
        path = ROOT / "docs" / f"{name}.schema.json"
        schema = json.loads(path.read_text(encoding="utf-8"))
        schema["$id"] = path.as_uri()
        Draft202012Validator.check_schema(schema)
        registry = registry.with_resource(schema["$id"], Resource.from_contents(schema))
        schemas[name] = schema
    return {name: Draft202012Validator(schema, registry=registry)
            for name, schema in schemas.items()}


def validate(binary, folder):
    validators = contracts()

    def read(command, target, *args):
        words = [command, target] if command else ["."]
        cwd = ROOT if command else ROOT / target
        result = subprocess.run(
            [binary, *words, *args, "--offline", "--format", "json"],
            capture_output=True, cwd=cwd, timeout=30, check=False,
        )
        assert result.returncode in (0, 1) and not result.stderr
        for marker in (str(ROOT), str(folder), "private-example"):
            assert marker.encode() not in result.stdout
        payload = json.loads(result.stdout)
        contract = "debug" if command else "diagnostics"
        errors = list(validators[contract].iter_errors(payload))
        if errors:
            raise AssertionError(f"{command} violates {errors[0].validator} at {errors[0].json_path}")
        report = payload.get("report", payload)
        assert bool(result.returncode) == bool(report["errors"])
        return payload

    def compare(*args):
        trace = read("debug", *args)
        report = read("", *args)
        # A check leaves out code that works as written.
        kept = [d for d in trace["report"]["diagnostics"] or [] if d["severity"] != "info"]
        trace["report"]["diagnostics"] = kept
        # IDs depend on the place of the root in its repository.
        for found in (report, trace["report"]):
            for item in found["diagnostics"] or []:
                item["id"] = "0" * 24
        assert report == trace["report"], "trace changed diagnostics"
        return trace

    provider = ("--schema", ROOT / "internal/provider/testdata/aws-schema.json",
                "--catalog", ROOT / "internal/provider/testdata/aws-catalog.json")
    for mode in ("symbolic", "concrete"):
        inputs = ("--var-file", "sample.inputs") if mode == "concrete" else ()
        queues = compare("examples/queues", "--mode", mode, *provider, *inputs)
        assert any(n["kind"] == "binding" for n in queues["nodes"])
        compare("examples/nulls", "--mode", mode)

    inputs = folder / "example.inputs"
    inputs.write_text("settings = null\nlabels = {}\n", encoding="utf-8")
    explained = read("explain", "local.delay", "--root", "examples/nulls", "--var-file", inputs)
    assert explained["query"]["kind"] == "query"
    assert any(n.get("origin") == "default_on_null" for n in explained["nodes"])

    # Exercise null lists and a trace with redacted metadata and a static error.
    (folder / "main.tf").write_text("locals {}\n", encoding="utf-8")
    compare(folder)
    (folder / "main.tf").write_text(
        'variable "secret" {\n sensitive = true\n default = "private-example"\n}\n'
        'locals { missing = try(var.undeclared, null) }\n', encoding="utf-8",
    )
    trace = compare(folder, "--mode", "concrete")
    assert any(d["code"] == "TFCK_REFERENCE" for d in trace["report"]["diagnostics"])
    assert any(n["sensitive"] for n in trace["nodes"])

    # Negative controls detect a validator that accepts raw expressions or bad ranges.
    modified = copy.deepcopy(trace)
    modified["nodes"][0]["value"] = "must be rejected"
    assert not validators["debug"].is_valid(modified)
    modified = copy.deepcopy(trace)
    modified["report"]["diagnostics"][0]["range"]["column"] = 0
    assert not validators["diagnostics"].is_valid(modified["report"])
    assert not validators["debug"].is_valid(modified)
    print("Debug, explain and diagnostic JSON match both local schemas")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", type=Path)
    with tempfile.TemporaryDirectory() as temporary:
        validate(parser.parse_args().binary.resolve(), Path(temporary))
