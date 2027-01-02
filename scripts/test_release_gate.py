"""Offline checks for candidate evidence. No network or credentials required."""

from datetime import datetime, timezone
import json
import unittest
from urllib.error import HTTPError

import release_gate as gate

SHA = "a" * 40
NOW = datetime(2026, 6, 1, tzinfo=timezone.utc)


def payload(key, items):
    return {"total_count": len(items), key: items}


class TestReleaseGate(unittest.TestCase):
    def setUp(self):
        self.runs, self.responses = [], {}
        for run_id, workflow in enumerate(gate.REQUIRED, 1):
            common = dict(status="completed", conclusion="success", head_sha=SHA, run_attempt=2)
            self.runs.append(dict(common, event="push", head_branch="main", run_number=4,
                                  id=run_id, path=".github/workflows/" + workflow,
                                  head_repository={"full_name": gate.REPO},
                                  run_started_at="2026-05-31T12:00:00Z"))
            jobs = [dict(common, run_id=run_id, name=name) for name in gate.REQUIRED[workflow]]
            if workflow == "release.yml":
                self.package = next(job for job in jobs if job["name"] == "package")
                self.package.update(started_at="2026-05-31T12:25:00Z", completed_at="2026-05-31T12:31:00Z")
            self.responses[f"/runs/{run_id}/attempts/2/jobs?per_page=100"] = payload("jobs", jobs)
        self.artifact = dict(name="tfck-" + SHA, id=77, expired=False, size_in_bytes=1024,
                             created_at="2026-05-31T12:30:00Z", expires_at="2026-07-01T00:00:00Z",
                             workflow_run={"id": 2, "head_sha": SHA})
        self.responses["/runs/2/artifacts?per_page=100"] = payload("artifacts", [self.artifact])
        self.runs_url = f"/runs?branch=main&head_sha={SHA}&per_page=100"
        self.responses[self.runs_url] = payload("workflow_runs", self.runs)

    def check(self):
        return gate.check(SHA, self.responses.__getitem__, NOW)

    def test_success(self):
        report = self.check()
        self.assertTrue(report["passed"])
        self.assertEqual(report["workflows"]["release.yml"]["artifact"]["id"], 77)

    def test_rate_limit(self):
        def limited(_):
            headers = {"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "1800000000"}
            raise HTTPError("url", 403, "fixture", headers, None)
        report = gate.check(SHA, limited)
        self.assertEqual(report["rate_limit_reset_unix"], 1800000000)
        self.assertFalse(report["passed"])

    def test_input_validation(self):
        for sha in ["", "main", "a" * 7, "z" * 40, "../invalid"]:
            self.assertFalse(gate.check(sha, self.fail)["passed"])
        self.assertEqual(gate.check("a" * 64, lambda _: {})["error"], "invalid_response")

    def test_latest_run_blocks_even_if_older_run_succeeded(self):
        self.runs.append(dict(self.runs[0], run_number=5, id=3, status="queued"))
        self.responses[self.runs_url]["total_count"] += 1
        for status, conclusion, expected in [
            ("queued", None, "pending"), ("in_progress", None, "pending"),
            ("completed", "cancelled", "cancelled"), ("completed", "failure", "unsuccessful_run")
        ]:
            self.runs[-1].update(status=status, conclusion=conclusion)
            report = self.check()
            self.assertFalse(report["passed"])
            self.assertEqual(report["workflows"]["ci.yml"]["status"], expected)

    def test_missing_or_wrong_run(self):
        for override in [dict(head_sha="b" * 40), dict(head_branch="feature"),
                         dict(event="pull_request"), dict(head_repository={"full_name": "fork/tfck"})]:
            self.setUp()
            self.runs[1].update(override)
            self.assertEqual(self.check()["workflows"]["release.yml"]["status"], "missing_run")

    def test_jobs(self):
        for override in [dict(conclusion="skipped"), dict(status="queued"), dict(name="other"),
                         dict(run_attempt=1), dict(run_id=9), dict(head_sha="b" * 40)]:
            self.setUp()
            self.responses["/runs/2/attempts/2/jobs?per_page=100"]["jobs"][0].update(override)
            self.assertFalse(self.check()["passed"])

    def test_checks_split_from_test_are_required(self):
        for name in ["fuzz", "mutate"]:
            self.setUp()
            response = self.responses["/runs/1/attempts/2/jobs?per_page=100"]
            jobs = [job for job in response["jobs"] if job["name"] != name]
            response.update(payload("jobs", jobs))
            self.assertEqual(self.check()["workflows"]["ci.yml"]["missing_jobs"], [name])

    def test_artifact(self):
        for override in [dict(expired=True), dict(expires_at="2026-06-01T00:00:00Z"),
                         dict(name="tfck-other"), dict(size_in_bytes=0), dict(expires_at="bad"),
                         dict(workflow_run={"id": 8, "head_sha": SHA}),
                         dict(created_at="2026-05-30T00:00:00Z")]:
            self.setUp()
            self.artifact.update(override)
            self.assertFalse(self.check()["passed"])
        for items in [[], [self.artifact, self.artifact]]:
            self.responses["/runs/2/artifacts?per_page=100"] = payload("artifacts", items)
            self.assertFalse(self.check()["passed"])

    def test_artifact_must_belong_to_selected_package_attempt(self):
        # A prior attempt can have the same workflow run ID, commit and name.
        for created in ["2026-05-31T12:24:59Z", "2026-05-31T12:31:01Z"]:
            self.artifact["created_at"] = created
            report = self.check()
            self.assertFalse(report["passed"])
            self.assertEqual(report["workflows"]["release.yml"]["status"], "wrong_artifact_origin")
        for field in ("started_at", "completed_at"):
            self.artifact["created_at"] = self.package[field]
            self.assertTrue(self.check()["passed"])

    def test_missing_attempt_window_blocks(self):
        for field in ("started_at", "completed_at"):
            self.setUp()
            del self.package[field]
            self.assertFalse(self.check()["passed"])

    def test_incomplete_and_malformed_responses(self):
        for response in [None, {}, {"total_count": 101, "workflow_runs": self.runs}]:
            self.assertFalse(gate.check(SHA, lambda _: response)["passed"])

    def test_errors_do_not_echo_details(self):
        for exc in [HTTPError("url", 403, "fixture", {}, None), TimeoutError("fixture")]:
            def fail(_):
                raise exc
            report = gate.check(SHA, fail)
            self.assertFalse(report["passed"])
            self.assertNotIn("fixture", json.dumps(report))


if __name__ == "__main__":
    unittest.main()
