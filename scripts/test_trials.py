"""Exercise the trial runner with synthetic snapshots and CLI reports."""

from contextlib import redirect_stdout
import hashlib
import io
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

import trials


class TestTrials(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.golden = self.root / "trials.json"
        self.projects = ("terraform-aws-fixture", "terraform-google-fixture")
        snapshots = {}
        for name in self.projects:
            root = self.root / name
            root.mkdir()
            data = b"locals { flag = true }\n"
            for stem in trials.STANDARD:
                (root / f"{stem}.tf").write_bytes(data)
            digest = hashlib.sha256(hashlib.sha256(data).digest() * len(trials.STANDARD))
            snapshots[name] = {"sha256": digest.hexdigest()}
        self.golden.write_text(json.dumps(snapshots), encoding="utf-8")
        for patcher in (
            patch.object(trials, "GOLDEN", self.golden),
            patch.object(trials, "PROJECTS", {f"fixture/{name}": "test" for name in self.projects}),
            patch.object(trials.subprocess, "run", side_effect=self.diagnose),
        ):
            patcher.start()
            self.addCleanup(patcher.stop)
        self.output = io.StringIO()
        self.calls = []
        self.rpc_error = False

    def diagnose(self, cmd, **kwargs):
        root = Path(cmd[cmd.index("--root") + 1])
        binaries = [cmd[i + 1] for i, arg in enumerate(cmd) if arg == "--provider-bin"]
        binary = binaries[0] if len(binaries) == 1 else tuple(binaries) if binaries else None
        if binary:
            self.assertEqual(cmd[cmd.index("--provider-validation") + 1], "rpc")
        else:
            self.assertNotIn("--provider-validation", cmd)
        self.calls.append((root.name, binary))
        loc = {"file": "main.tf", "line": 1}
        diagnostics = [{"severity": "warning", "code": "TFCK_WARNING", "range": loc}]
        if binary is None:
            diagnostics.append({"severity": "deferred", "code": "TFCK_SCHEMA", "range": loc})
        elif self.rpc_error:
            diagnostics.append({"severity": "error", "code": "TFCK_EXPRESSION", "range": loc})
        if (root / "trial.tf").is_file():
            diagnostics.extend({"severity": "error", "code": code, "range": {"file": "trial.tf", "line": line}}
                               for line, code in ((1, "TFCK_REFERENCE"), (2, "TFCK_EACH")))
        errors = sum(d["severity"] == "error" for d in diagnostics)
        deferred = sum(d["severity"] == "deferred" for d in diagnostics)
        return subprocess.CompletedProcess(cmd, int(errors > 0), json.dumps({
            "diagnostics": diagnostics, "errors": errors, "deferred": deferred,
        }))

    def run_trials(self, *args):
        with redirect_stdout(self.output):
            trials.main(["--sources", str(self.root), *args])
        return self.output.getvalue()

    def test_optional_rpc_and_deferred_totals(self):
        output = self.run_trials("--provider-bin", "aws=aws-fixture", "--provider-bin", "google=google-fixture")
        self.assertEqual(self.calls, [
            (self.projects[0], None), (self.projects[0], "hashicorp/aws=aws-fixture"),
            (self.projects[1], None), (self.projects[1], "hashicorp/google=google-fixture"),
        ])
        table = output[output.index("| Project"):]
        self.assertIn(f"| {self.projects[0]} | 1 (TFCK_SCHEMA: 1) | 0 |", table)
        self.assertIn("| Total | 2 (TFCK_SCHEMA: 2) | 0 |", table)
        self.assertNotIn("TFCK_WARNING", table)

    def test_google_beta_runs_with_stable_google_in_one_invocation(self):
        self.run_trials("--provider-bin", "google=stable-fixture", "--provider-bin", "google-beta=beta-fixture")
        self.assertEqual(self.calls, [
            (self.projects[0], None), (self.projects[1], None),
            (self.projects[1], ("hashicorp/google=stable-fixture", "hashicorp/google-beta=beta-fixture")),
        ])

    def test_update_verify_and_reject_symbolic_rpc_error(self):
        before = self.golden.read_bytes()
        self.rpc_error = True
        with self.assertRaisesRegex(SystemExit, "symbolic: 1 errors with provider"):
            self.run_trials("--update", "--provider-bin", "aws=aws-fixture")
        self.assertEqual(self.golden.read_bytes(), before)
        self.assertIn("0; 1/2 projects", self.output.getvalue())
        self.rpc_error = False
        self.calls.clear()
        self.run_trials("--update")
        updated = json.loads(self.golden.read_text(encoding="utf-8"))
        for name in self.projects:
            self.assertEqual(updated[name]["sha256"], json.loads(before)[name]["sha256"])
            for mode in ("symbolic", "concrete"):
                for profile in ("compatible", "strict"):
                    self.assertEqual(updated[name][mode][profile], {"TFCK_SCHEMA": 1, "TFCK_WARNING": 1})
        self.run_trials("--verify")
        self.assertTrue(all(binary is None for _, binary in self.calls))
        self.assertIn("| not run |", self.output.getvalue())


if __name__ == "__main__":
    unittest.main()
