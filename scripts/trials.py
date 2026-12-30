#!/usr/bin/env python3
"""Compare tfck's diagnostic counts on pinned public module snapshots."""

import argparse
import collections
import json
import hashlib
import pathlib
import subprocess
import tempfile
import time
import math
import urllib.request

PROJECTS = {
    "terraform-aws-modules/terraform-aws-vpc": "de96717ffa9ef9315ea14687055c0d53f85db5c6",
    "terraform-aws-modules/terraform-aws-security-group": "b3c1b2e8beff9671960f874f5569d77c803b0127",
    "terraform-google-modules/terraform-google-network": "42394da38ac040c7486308a76f5cbdc5491b5780"
}
STANDARD = ("main", "outputs", "variables", "versions")


def sources(name):
    yield from STANDARD
    if name == "terraform-aws-vpc":
        yield "vpc-flow-logs"
    if name == "terraform-google-network":
        for child in ("vpc", "subnets", "routes", "firewall-rules", "private-service-access"):
            for stem in STANDARD:
                if child != "private-service-access" or stem != "outputs":
                    yield f"modules/{child}/{stem}"


def run(args, repository, revision, stage):
    name = repository.split("/")[1]
    root = stage / name
    size = 0
    digest = hashlib.sha256()
    for stem in sources(name):
        path = root / f"{stem}.tf"
        path.parent.mkdir(parents=True, exist_ok=True)
        if args.sources:
            data = (args.sources / name / f"{stem}.tf").read_bytes()
        else:
            url = f"https://raw.githubusercontent.com/{repository}/{revision}/{stem}.tf"
            with urllib.request.urlopen(url, timeout=20) as response:
                data = response.read()
        path.write_bytes(data)
        size += len(data)
        digest.update(hashlib.sha256(data).digest())
    if args.verify:
        golden = json.loads(pathlib.Path(__file__).with_name("trials.json").read_text())[name]
        if golden["sha256"] != digest.hexdigest():
            raise SystemExit(f"{name} source snapshot changed")
        for profile in ("compatible", "strict"):
            for mode in ("symbolic", "concrete"):
                args.profile, args.mode = profile, mode
                diagnose(args, root, name, size, golden[mode][profile])
        args.profile, args.mode = "compatible", "symbolic"
    if args.mutate or args.verify:
        (root / "trial.tf").write_text(
            'output "trial_missing" { value = var.tfck_undeclared }\n'
            'resource "trial_probe" "numbers" { for_each = toset([1]) }\n',
            encoding="utf-8",
        )
    diagnose(args, root, name, size)


def diagnose(args, root, name, size, expected=None):
    result = subprocess.run(
        [args.binary, "diagnose", "--profile", args.profile, "--mode", args.mode, "--format", "json", "--root", str(root)],
        capture_output=True, timeout=60, check=False,
    )
    if result.returncode not in (0, 1):
        raise SystemExit(f"{name}: unexpected status {result.returncode}")
    report = json.loads(result.stdout)
    counts = collections.Counter(d["code"] for d in report["diagnostics"] or [])
    print(name, size, "bytes", report["errors"], "errors", report["deferred"],
          "deferred", dict(sorted(counts.items())))
    if expected is not None:
        if counts != expected or report["errors"] != expected.get("TFCK_REQUIRED", 0):
            raise SystemExit(f"{name} {args.profile} {args.mode} needs diagnostic review")
        if result.returncode != int(report["errors"] > 0):
            raise SystemExit(f"{name} exit status mismatch")
    if args.measure and (not args.verify or (expected is not None and
            args.profile == "compatible" and args.mode == "symbolic")):
        durations = []
        for _ in range(30):
            start = time.monotonic()
            repeat = subprocess.run(result.args, capture_output=True, timeout=60, check=False)
            durations.append((time.monotonic() - start) * 1000)
            if (repeat.returncode,repeat.stdout) != (result.returncode,result.stdout):
                raise SystemExit(f"{name}: inconsistent repeated diagnosis")
        print(name, "30 cold processes, p95 ms", round(sorted(durations)[math.ceil(len(durations)*0.95)-1], 1))
    if args.mutate or (args.verify and expected is None):
        detected = {(d["range"]["line"], d["code"]) for d in report["diagnostics"]
                    if d["range"]["file"] == "trial.tf" and d["severity"] == "error"}
        if not {(1, "TFCK_REFERENCE"), (2, "TFCK_EACH")} <= detected:
            raise SystemExit(f"{name}: a seeded error was missed")
    if args.details:
        for d in report["diagnostics"] or []:
            loc = d["range"]
            print(d["severity"], d["code"], loc["file"], loc["line"])


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", default="tfck", help="path to a built tfck executable")
    parser.add_argument("--sources", type=pathlib.Path, help="use existing source snapshots")
    parser.add_argument("--profile", choices=("compatible", "strict"), default="compatible")
    parser.add_argument("--mode", choices=("concrete", "symbolic"), default="symbolic")
    parser.add_argument("--measure", action="store_true", help="check repeatability over 30 cold CLI processes")
    parser.add_argument("--mutate", action="store_true", help="inject two errors in temporary copies")
    parser.add_argument("--verify", action="store_true", help="check both modes and profiles, then seed two errors")
    parser.add_argument("--details", action="store_true")
    options = parser.parse_args()
    with tempfile.TemporaryDirectory() as tmp:
        for repo, ref in PROJECTS.items():
            run(options, repo, ref, pathlib.Path(tmp))
