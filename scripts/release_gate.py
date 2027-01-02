"""Check public GitHub Actions evidence for a single tfck commit."""

from datetime import datetime, timezone
from http.client import HTTPException
import json
import re
import sys
from urllib.error import HTTPError
from urllib.request import Request, urlopen

REPO = "mkusaka/tfck"
API = f"https://api.github.com/repos/{REPO}/actions"
REQUIRED = {
    "ci.yml": {"test", "fuzz", "mutate", "lint", "compatibility (ubuntu-latest)", "compatibility (macos-15)", "proof"},
    "release.yml": {"package", "native (macos-15)", "native (windows-2025)"},
    "crosscheck.yml": {"crash", "equivalent forms", "terraform", "properties", "mistakes", "coverage"},
    "providers.yml": {"oracle"},  # Start it by hand if the commit did not.
}


class Blocked(Exception):
    """A fixed, public-safe reason for missing evidence."""


def fetch(endpoint):
    request = Request(API + endpoint, headers={
        "Accept": "application/vnd.github+json",
        "Cache-Control": "no-cache",
        "X-GitHub-Api-Version": "2022-11-28",
        "User-Agent": "tfck-release-gate",
    })
    with urlopen(request, timeout=20) as response:
        if response.status != 200:
            raise Blocked("unexpected_http_status")
        return json.load(response)


def records(get, endpoint, key):
    separator = "&" if "?" in endpoint else "?"
    payload = get(endpoint + separator + "per_page=100")
    items = payload[key]
    if (not isinstance(items, list) or type(payload["total_count"]) is not int
            or payload["total_count"] != len(items) or not all(isinstance(x, dict) for x in items)):
        raise Blocked("incomplete_response")
    return items


def number(value):
    if type(value) is not int or value <= 0:
        raise Blocked("invalid_identifier")
    return value


def instant(value):
    stamp = datetime.fromisoformat(value.replace("Z", "+00:00"))
    if stamp.tzinfo is None:
        raise Blocked("invalid_timestamp")
    return stamp


def check_workflow(get, runs, sha, workflow, result, now):
    candidates = [run for run in runs
                  if run["path"] == ".github/workflows/" + workflow
                  and run["head_branch"] == "main" and run["head_sha"] == sha
                  and run["event"] in {"push", "workflow_dispatch"}
                  and run["head_repository"]["full_name"] == REPO]
    if not candidates:
        raise Blocked("missing_run")
    run = max(candidates, key=lambda item: number(item["run_number"]))
    run_id = result["run_id"] = number(run["id"])
    attempt = result["attempt"] = number(run["run_attempt"])
    if run["status"] != "completed":
        raise Blocked("pending")
    if run["conclusion"] != "success":
        raise Blocked("cancelled" if run["conclusion"] == "cancelled" else "unsuccessful_run")

    jobs = records(get, f"/runs/{run_id}/attempts/{attempt}/jobs", "jobs")
    by_name = {}
    for job in jobs:
        if (job["run_id"] != run_id or job["head_sha"] != sha
                or job.get("run_attempt", attempt) != attempt or job["name"] in by_name):
            raise Blocked("inconsistent_jobs")
        if job["status"] != "completed" or job["conclusion"] != "success":
            raise Blocked("unsuccessful_job")
        by_name[job["name"]] = job
    if missing := REQUIRED[workflow] - by_name.keys():
        result["missing_jobs"] = sorted(missing)
        raise Blocked("missing_jobs")
    result["jobs"] = sorted(REQUIRED[workflow])

    if workflow == "release.yml":
        artifacts = records(get, f"/runs/{run_id}/artifacts", "artifacts")
        matches = [item for item in artifacts if item["name"] == f"tfck-{sha}"]
        if len(matches) != 1:
            raise Blocked("missing_or_ambiguous_artifact")
        artifact = matches[0]
        origin = artifact["workflow_run"]
        # Artifact metadata identifies a run but lacks an attempt number.
        # Limit it to the successful package job of this exact attempt.
        package = by_name["package"]
        created = instant(artifact["created_at"])
        if (origin["id"] != run_id or origin["head_sha"] != sha
                or created < instant(run["run_started_at"])
                or not instant(package["started_at"]) <= created <= instant(package["completed_at"])):
            raise Blocked("wrong_artifact_origin")
        expires = instant(artifact["expires_at"])
        if artifact["expired"] is not False or expires <= (now or datetime.now(timezone.utc)):
            raise Blocked("expired_artifact")
        result["artifact"] = {"id": number(artifact["id"]), "bytes": number(artifact["size_in_bytes"]),
                              "expires_at": expires.isoformat()}
    result["status"] = "passed"


def check(sha, get=fetch, now=None):
    report = {"repository": REPO, "passed": False}
    if not re.fullmatch(r"(?:[0-9a-f]{40}|[0-9a-f]{64})", sha):
        return {**report, "error": "full_commit_sha_required"}
    report["commit"] = sha
    try:
        runs = records(get, f"/runs?branch=main&head_sha={sha}", "workflow_runs")
        workflows = report["workflows"] = {}
        for workflow in REQUIRED:
            result = workflows[workflow] = {}
            try:
                check_workflow(get, runs, sha, workflow, result, now)
            except Blocked as exc:
                result["status"] = str(exc)
        report["passed"] = all(result["status"] == "passed" for result in workflows.values())
    except Blocked as exc:
        report["error"] = str(exc)
    except HTTPError as exc:
        report["error"] = f"http_{exc.code}"
        if exc.headers and exc.headers.get("X-RateLimit-Remaining") == "0":
            reset = exc.headers.get("X-RateLimit-Reset", "")
            if re.fullmatch(r"[0-9]{1,12}", reset):
                report["rate_limit_reset_unix"] = int(reset)
    except (HTTPException, OSError):
        report["error"] = "network_failure"
    except (KeyError, TypeError, AttributeError, ValueError, OverflowError, RecursionError):
        report["error"] = "invalid_response"
    return report


if __name__ == "__main__":
    report = check(sys.argv[1] if len(sys.argv) == 2 else "")
    print(json.dumps(report, sort_keys=True))
    sys.exit(0 if report["passed"] else 1)
