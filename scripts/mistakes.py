#!/usr/bin/env python3
"""Put one mistake at a time into modules that terraform validate accepts, and
compare what terraform validate and tfck report.

    mistakes.py TERRAFORM TFCK COUNT SEED MODULE_DIR...

The modules need no module calls. Their providers are downloaded, or taken from
the plugin cache of Terraform. Nothing is planned, so no credentials are used.
It exits 1 if tfck misses an error that Terraform finds.
"""
import collections
import concurrent.futures
import json
import os
import random
import re
import shutil
import subprocess
import sys
import tempfile

PATTERNS = {
    "argument name": r"^( +)([a-z_]{3,})( +=)",
    "block name": r"^( {2,})([a-z_]{3,})( \{)",
    "input or local": r"((?:var|local)\.)([a-z_0-9]{3,})()",
    "attribute": r"(\b[a-z]+_[a-z_0-9]+\.[a-z_0-9]+(?:\[[^\]]*\])?\.)([a-z_]{2,})()",
    "function": r"([ (\[{=])([a-z]{4,}[a-z0-9]*)(\()",
}
LINES = {
    "value in a list": r'^( {2,}[a-z_]+ += )([^\n{\[(]*[^\n{\[(, ])$',
    "list as a value": r"^( {2,}[a-z_]+ += )\[([^\n\],]+)\]$",
    "missing line": r'^( {2,}[a-z_]+ += )([^\n{\[(]*[^\n{\[(, ])$',
    "text": r'^( {2,}[a-z_]+ += )"([A-Za-z][A-Za-z_.0-9-]{2,})"$',
    "number": r"^( {2,}[a-z_]+ += )(\d+)$",
}
KEPT = {"source", "version", "type", "description", "default", "condition", "error_message", "content"}


def run(args, cwd):
    return subprocess.run(args, cwd=cwd, capture_output=True, text=True, timeout=600).stdout


def diagnostics(text):
    return json.loads(text[text.index("{"):])["diagnostics"]


def errors(found):
    return [d for d in found if d["severity"] == "error"]


def prepare(source, target, terraform, tfck):
    """A copy that both tools accept, or None."""
    shutil.copytree(source, target, ignore=shutil.ignore_patterns(".terraform*", "*.tftest.hcl", "examples", "test", "tests"))
    try:
        run([terraform, "init", "-backend=false", "-input=false"], target)
        if errors(diagnostics(run([terraform, "validate", "-json"], target))):
            return None
        run([tfck, "schema", "."], target)
        found = diagnostics(run([tfck, ".", "--format", "json", "--offline"], target))
    except (ValueError, subprocess.SubprocessError):
        return None
    usable = not errors(found) and not any(d["code"] == "TFCK_SCHEMA" for d in found)
    return target if usable else None


def typo(rng, word):
    at = rng.randrange(1, max(len(word) - 1, 2))
    kind = rng.randrange(3)
    if kind == 0 and len(word) > 2:
        return word[:at] + word[at + 1:]
    if kind == 1 and at + 1 < len(word) and word[at] != word[at + 1]:
        return word[:at] + word[at + 1] + word[at] + word[at + 2:]
    return word[:at] + word[at - 1] + word[at:]


def mistake(rng, module):
    name = rng.choice(sorted(f for f in os.listdir(module) if f.endswith(".tf")))
    with open(os.path.join(module, name), encoding="utf-8") as f:
        text = f.read()
    kind = rng.choice([*PATTERNS, *LINES])
    matches = list(re.finditer({**PATTERNS, **LINES}[kind], text, re.M))
    if not matches:
        return None
    m = rng.choice(matches)
    word = m.group(2) if kind in PATTERNS else m.group(1).split("=")[0].strip()
    if word in KEPT:
        return None
    head, value = m.group(1), m.group(2)
    new = {
        "value in a list": lambda: f"{head}[{value}]",
        "list as a value": lambda: head + value,
        "missing line": lambda: "",
        "text": lambda: f'{head}"{typo(rng, value)}"',
        "number": lambda: f'{head}"{value}x"',
    }.get(kind, lambda: head + typo(rng, value) + m.group(3))()
    line = text.count("\n", 0, m.start()) + 1
    return kind, name, text[:m.start()] + new + text[m.end():], f"{name}:{line} {m.group(0).strip()} -> {new.strip()}"


def compare(module, change, target, terraform, tfck):
    kind, name, text, label = change
    os.mkdir(target)
    for entry in os.listdir(module):
        path = os.path.join(module, entry)
        if os.path.isdir(path):
            os.symlink(path, os.path.join(target, entry))
        else:
            shutil.copy(path, target)
    with open(os.path.join(target, name), "w", encoding="utf-8") as f:
        f.write(text)
    try:
        theirs = errors(diagnostics(run([terraform, "validate", "-json"], target)))
        ours = errors(diagnostics(run([tfck, ".", "--format", "json", "--offline"], target)))
    except (ValueError, subprocess.SubprocessError):
        return None
    finally:
        shutil.rmtree(target)
    return kind, bool(theirs), bool(ours), label, theirs[0]["summary"] if theirs else ""


def main():
    terraform, tfck = (os.path.abspath(p) for p in sys.argv[1:3])
    count, rng, sources = int(sys.argv[3]), random.Random(int(sys.argv[4])), sys.argv[5:]
    with tempfile.TemporaryDirectory() as work, concurrent.futures.ThreadPoolExecutor(os.cpu_count() // 2 or 1) as pool:
        copies = [os.path.join(work, f"module{i}") for i in range(len(sources))]
        modules = [m for m in pool.map(lambda p: prepare(*p, terraform, tfck), zip(sources, copies)) if m]
        if not modules:
            sys.exit("No module that both tools accept.")
        changes = []
        for _ in range(count * 20):
            module = rng.choice(modules)
            change = mistake(rng, module)
            if change and len(changes) < count:
                changes.append((module, change, os.path.join(work, f"change{len(changes)}")))
        results = [r for r in pool.map(lambda c: compare(*c, terraform, tfck), changes) if r]
    table = collections.defaultdict(collections.Counter)
    for kind, theirs, ours, _, _ in results:
        table[kind]["both" if theirs and ours else "terraform only" if theirs else "tfck only" if ours else "neither"] += 1
    print(f"{len(modules)} modules, {len(results)} mistakes")
    for kind in sorted(table):
        print(f"{kind}: " + ", ".join(f"{k} {n}" for k, n in sorted(table[kind].items())))
    missed = [r for r in results if r[1] and not r[2]]
    for _, _, _, label, summary in missed:
        print("missed:", label, "|", summary)
    sys.exit(1 if missed else 0)


if __name__ == "__main__":
    main()
