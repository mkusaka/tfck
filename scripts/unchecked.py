#!/usr/bin/env python3
"""Count what tfck leaves unchecked in modules that are valid.

    unchecked.py TFCK LIMITS MODULE_DIR...

An error is a false alarm. A deferred finding admits that something was not
checked. A resource without instances in any analysis is easily overlooked:
little is said about its body, and nothing if tfck was wrong about its count.
LIMITS is a JSON file with the largest permitted numbers for each module. Lower
them after an improvement. It exits 1 if one is exceeded.
"""
import json
import os
import re
import subprocess
import sys


def measure(tfck, module):
    # Fixtures for tests are often no modules by themselves.
    places = ["*.tf"] + sorted(d.name for d in os.scandir(module) if d.is_dir() and d.name[0] != "." and d.name != "test"
                               and any(name.endswith(".tf") for _, _, names in os.walk(d) for name in names))
    run = subprocess.run([tfck, *places, "--offline", "--format", "json"], cwd=module, capture_output=True, text=True,
                         env={**os.environ, "TFCK_SLOWEST": "0"}, timeout=300)
    report = json.loads(run.stdout)
    resources, empty = map(int, re.search(r"(\d+) resources, (\d+) of them without instances", run.stderr).groups())
    for d in report["diagnostics"]:
        if d["severity"] in ("error", "deferred"):
            place = d["range"]
            print(f"{d['severity']}: {os.path.basename(module)} {place['file']}:{place['line']} [{d['code']}] {d['message']}", file=sys.stderr)
    print("".join(f"{line}\n" for line in run.stderr.splitlines() if line.startswith("no instances")), end="", file=sys.stderr)
    return resources, {"errors": report["errors"], "deferred": report["deferred"], "without instances": empty}


def main():
    tfck, limits, modules = os.path.abspath(sys.argv[1]), sys.argv[2], sys.argv[3:]
    with open(limits, encoding="utf-8") as f:
        limits = json.load(f)
    exceeded = []
    print("| Module | Resources | Errors | Deferred | Without instances |\n| --- | --- | --- | --- | --- |")
    for module in modules:
        name = os.path.basename(module)
        resources, counts = measure(tfck, module)
        print(f"| {name} | {resources} | " + " | ".join(f"{n} (limit {limits[name][k]})" for k, n in counts.items()) + " |")
        exceeded += [f"{name}: {n} {k}, more than {limits[name][k]}" for k, n in counts.items() if n > limits[name][k]]
    for line in exceeded:
        print(line)
    sys.exit(1 if exceeded else 0)


if __name__ == "__main__":
    main()
