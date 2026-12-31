#!/usr/bin/env python3
"""Compare tfck's diagnostic counts on pinned public module snapshots."""

import argparse
import collections
import hashlib
import json
import math
import pathlib
import subprocess
import tempfile
import time
import urllib.request

PROJECTS = {
    "terraform-aws-modules/terraform-aws-vpc": "de96717ffa9ef9315ea14687055c0d53f85db5c6",
    "terraform-aws-modules/terraform-aws-security-group": "b3c1b2e8beff9671960f874f5569d77c803b0127",
    "terraform-google-modules/terraform-google-network": "42394da38ac040c7486308a76f5cbdc5491b5780"
}
STANDARD = ("main", "outputs", "variables", "versions")
GOLDEN = pathlib.Path(__file__).with_name("trials.json")


def sources(name):
    yield from STANDARD
    if name == "terraform-aws-vpc":
        yield "vpc-flow-logs"
    if name == "terraform-google-network":
        for child in ("vpc", "subnets", "routes", "firewall-rules", "private-service-access"):
            for stem in STANDARD:
                if child != "private-service-access" or stem != "outputs":
                    yield f"modules/{child}/{stem}"


def stage_sources(args, repository, revision, stage):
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
    return root, size, digest.hexdigest()


def diagnose(args, root, size, profile, mode, provider_bins=(), measure=False, seeded=False):
    label = f"{root.name} {profile} {mode}"
    cmd = [args.binary, "diagnose", "--profile", profile, "--mode", mode, "--format", "json", "--root", str(root)]
    if provider_bins:
        cmd += ["--provider-validation", "rpc"]
        for binary in provider_bins:
            cmd += ["--provider-bin", binary]
        label += " (with provider)"
    else:
        label += " (without provider)"
    if seeded:
        label += " (seeded)"
    result = subprocess.run(cmd, capture_output=True, timeout=60, check=False)
    if result.returncode not in (0, 1):
        raise SystemExit(f"{label}: unexpected status {result.returncode}")
    report = json.loads(result.stdout)
    if result.returncode != int(report["errors"] > 0):
        raise SystemExit(f"{label}: exit status mismatch")
    diagnostics = report["diagnostics"] or []
    counts = collections.Counter(d["code"] for d in diagnostics)
    print(label, size, "bytes", report["errors"], "errors", report["deferred"],
          "deferred", dict(sorted(counts.items())))
    if measure:
        durations = []
        for _ in range(30):
            start = time.monotonic()
            repeat = subprocess.run(cmd, capture_output=True, timeout=60, check=False)
            durations.append((time.monotonic() - start) * 1000)
            if (repeat.returncode, repeat.stdout) != (result.returncode, result.stdout):
                raise SystemExit(f"{label}: inconsistent repeated diagnosis")
        print(label, "30 cold processes, p95 ms", round(sorted(durations)[math.ceil(len(durations) * 0.95) - 1], 1))
    if seeded:
        detected = {(d["range"]["line"], d["code"]) for d in diagnostics
                    if d["range"]["file"] == "trial.tf" and d["severity"] == "error"}
        if not {(1, "TFCK_REFERENCE"), (2, "TFCK_EACH")} <= detected:
            raise SystemExit(f"{label}: a seeded error was missed")
    if args.details:
        for d in diagnostics:
            loc = d["range"]
            print(d["severity"], d["code"], loc["file"], loc["line"])
    deferred = collections.Counter(d["code"] for d in diagnostics if d["severity"] == "deferred")
    return report["errors"], dict(sorted(counts.items())), deferred


def print_coverage(profile, mode, projects):
    def cell(counts):
        if counts is None:
            return "not run"
        if not counts:
            return "0"
        by_code = ", ".join(f"{code}: {n}" for code, n in sorted(counts.items()))
        return f"{sum(counts.values())} ({by_code})"

    print(f"\nDeferred findings: {profile} {mode}")
    print("| Project | Without provider | With provider |")
    print("| --- | --- | --- |")
    offline_total, rpc_total = collections.Counter(), collections.Counter()
    rpc_runs = 0
    for name, (offline, rpc) in projects.items():
        print(f"| {name} | {cell(offline)} | {cell(rpc)} |")
        offline_total.update(offline)
        if rpc is not None:
            rpc_total.update(rpc)
            rpc_runs += 1
    total = cell(rpc_total if rpc_runs else None)
    if 0 < rpc_runs < len(projects):
        total += f"; {rpc_runs}/{len(projects)} projects"
    print(f"| Total | {cell(offline_total)} | {total} |")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", default="tfck", help="path to a built tfck executable")
    parser.add_argument("--sources", type=pathlib.Path, help="use existing source snapshots")
    parser.add_argument("--profile", choices=("compatible", "strict"), default="compatible")
    parser.add_argument("--mode", choices=("concrete", "symbolic"), default="symbolic")
    parser.add_argument("--measure", action="store_true", help="check repeatability over 30 cold CLI processes")
    parser.add_argument("--mutate", action="store_true", help="inject two errors in temporary copies")
    parser.add_argument("--provider-bin", action="append", default=[], metavar="NAME=FILE",
                        help="trusted local executable for aws, google, or google-beta (repeatable)")
    snapshot = parser.add_mutually_exclusive_group()
    snapshot.add_argument("--verify", action="store_true", help="check both modes and profiles, then seed two errors")
    snapshot.add_argument("--update", action="store_true", help="rewrite reviewed provider-free counts for both modes and profiles")
    parser.add_argument("--details", action="store_true")
    args = parser.parse_args(argv)
    providers = {}
    for assignment in args.provider_bin:
        name, _, binary = assignment.partition("=")
        if name not in ("aws", "google", "google-beta") or not binary or name in providers:
            parser.error("--provider-bin requires aws=FILE, google=FILE, or google-beta=FILE, once per provider")
        providers[name] = f"hashicorp/{name}={binary}"

    matrix = args.verify or args.update
    golden = json.loads(GOLDEN.read_text(encoding="utf-8")) if matrix else {}
    configurations = [(profile, mode) for profile in ("compatible", "strict")
                      for mode in ("symbolic", "concrete")] if matrix else [(args.profile, args.mode)]
    coverage = {config: {} for config in configurations}
    failures = []
    with tempfile.TemporaryDirectory() as tmp:
        for repo, ref in PROJECTS.items():
            root, size, digest = stage_sources(args, repo, ref, pathlib.Path(tmp))
            name = root.name
            if matrix and golden[name]["sha256"] != digest:
                raise SystemExit(f"{name} source snapshot changed")
            family = name.split("-")[1]
            binaries = [providers[p] for p in (family, family + "-beta") if p in providers]
            for profile, mode in configurations:
                label = f"{name} {profile} {mode}"
                measure = args.measure and (not matrix or (profile, mode) == ("compatible", "symbolic"))
                errors, counts, offline = diagnose(args, root, size, profile, mode, measure=measure)
                if mode == "symbolic" and errors:
                    failures.append(f"{label}: {errors} errors without provider")
                elif matrix and (errors != counts.get("TFCK_REQUIRED", 0) or
                                 args.verify and counts != golden[name][mode][profile]):
                    failures.append(f"{label} needs diagnostic review")
                if args.update:
                    golden[name].setdefault(mode, {})[profile] = counts
                rpc = None
                if binaries:
                    errors, _, rpc = diagnose(args, root, size, profile, mode, provider_bins=binaries)
                    if mode == "symbolic" and errors:
                        failures.append(f"{label}: {errors} errors with provider")
                coverage[profile, mode][name] = (offline, rpc)
            if args.mutate or args.verify:
                (root / "trial.tf").write_text(
                    'output "trial_missing" { value = var.tfck_undeclared }\n'
                    'resource "trial_probe" "numbers" { for_each = toset([1]) }\n',
                    encoding="utf-8",
                )
                profile, mode = ("compatible", "symbolic") if args.verify else (args.profile, args.mode)
                diagnose(args, root, size, profile, mode, seeded=True)
    for (profile, mode), projects in coverage.items():
        print_coverage(profile, mode, projects)
    if failures:
        raise SystemExit("\n".join(failures))
    if args.update:
        with tempfile.TemporaryDirectory(dir=GOLDEN.parent) as tmp:
            updated = pathlib.Path(tmp) / GOLDEN.name
            updated.write_text(json.dumps(golden, indent=2) + "\n", encoding="utf-8")
            updated.replace(GOLDEN)


if __name__ == "__main__":
    main()
