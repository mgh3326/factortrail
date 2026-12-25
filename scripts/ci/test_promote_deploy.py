"""Regression checks for the Factortrail promotion workflow."""

import json
import os
from pathlib import Path
import runpy
import tempfile
import unittest
from unittest.mock import patch

import yaml


ROOT = Path(os.environ.get("FACTORTRAIL_TEST_ROOT", Path(__file__).resolve().parents[2]))
HELPER = Path("deploy/promote_deploy.py")
PROMOTION = ROOT / ".github/workflows/promote-deploy.yml"
PUBLISH = ROOT / ".github/workflows/publish.yml"
SHA = "a" * 40
DIGEST = "sha256:" + "b" * 64
REPO = "mgh3326/factortrail"


class PromotionChecks(unittest.TestCase):
    def test_workflow_loads_approved_helper(self):
        workflow = PROMOTION.read_text()
        self.assertIn("vars.FACTORTRAIL_PROMOTION_CODE_SHA", workflow)
        self.assertIn('git show "$TOOL_SHA:deploy/promote_deploy.py"', workflow)
        self.assertIn('/usr/bin/python3 "${RUNNER_TEMP}/promote_deploy.py"', workflow)

    def test_helper_is_in_the_deploy_approval_policy(self):
        policy = yaml.safe_load((ROOT / ".mergewake/policy.yaml").read_text())
        helper = HELPER if (ROOT / HELPER).exists() else Path("scripts/ci/promote_deploy.py")
        self.assertTrue(any(path == str(helper) or (path == "deploy/**" and helper.parts[0] == "deploy")
                            for rule in policy["deploy_approval"] for path in rule["paths"]))

    def test_ci_and_publish_each_trigger_reconciliation_with_a_queue(self):
        workflow = yaml.safe_load(PROMOTION.read_text())
        triggers = workflow[True]["workflow_run"]  # PyYAML interprets 'on' as a YAML 1.1 boolean.
        with self.subTest("completion triggers"):
            self.assertEqual(set(triggers["workflows"]), {"CI", "Publish image"})
        with self.subTest("promotion queue"):
            self.assertEqual(workflow["jobs"]["promote"]["concurrency"].get("queue"), "max")

    def test_manual_dispatch_requires_environment_and_binds_both_digests(self):
        jobs = yaml.safe_load(PROMOTION.read_text())["jobs"]
        with self.subTest("workflow environment"):
            self.assertEqual(jobs.get("approve", {}).get("environment"), "factortrail-deploy-approval")
            self.assertIn("needs.approve.result == 'success'", jobs["promote"]["if"])
        with self.subTest("digest comparison"):
            check = self.helper()["check_approved_digests"]
            check("none", DIGEST, "none", DIGEST)
            with self.assertRaisesRegex(SystemExit, "Approval digests differ"):
                check("none", DIGEST, "sha256:" + "c" * 64, DIGEST)
            with self.assertRaisesRegex(SystemExit, "Approval digests differ"):
                check("none", "sha256:" + "c" * 64, "none", DIGEST)

    def test_arm64_and_amd64_must_both_be_runnable(self):
        check = self.helper()["require_platforms"]
        amd = {"platform": {"os": "linux", "architecture": "amd64"}}
        arm = {"platform": {"os": "linux", "architecture": "arm64"}}
        check({"manifests": [amd, arm]})
        attestation = {**arm, "annotations": {"vnd.docker.reference.type": "attestation-manifest"}}
        with self.assertRaisesRegex(SystemExit, "linux/amd64 and linux/arm64"):
            check({"manifests": [amd, attestation]})

    def test_publish_artifact_uses_build_metadata_and_exact_attempt(self):
        workflow = PUBLISH.read_text()
        with self.subTest("publisher"):
            self.assertIn("--metadata-file", workflow)
            self.assertIn("published-digest-${{ github.run_attempt }}", workflow)
        with self.subTest("consumer"):
            helper = self.helper()
            attempt = {"id": 1234, "run_attempt": 1, "head_sha": SHA, "conclusion": "success"}
            event = {"workflow_run": {**attempt, "path": ".github/workflows/publish.yml"}}

            def command(*args):
                if args[:2] == ("gh", "api"):
                    self.assertEqual(args[2], f"repos/{REPO}/actions/runs/1234/attempts/1")
                    return json.dumps(attempt)
                self.assertEqual(args[:-1], ("gh", "run", "download", "1234", "--repo",
                                             REPO, "--name", "published-digest-1", "--dir"))
                (Path(args[-1]) / "digest.txt").write_text(DIGEST + "\n")
                return ""

            with tempfile.TemporaryDirectory() as directory:
                event_path = Path(directory) / "event.json"
                event_path.write_text(json.dumps(event))
                with patch.dict(os.environ, GITHUB_EVENT_NAME="workflow_run",
                                GITHUB_EVENT_PATH=str(event_path)):
                    with patch.dict(helper["publish_attempt"].__globals__, run=command):
                        selected = helper["publish_attempt"](REPO, SHA)
                        self.assertEqual(helper["published_digest"](REPO, selected), DIGEST)

    @staticmethod
    def helper():
        path = ROOT / HELPER
        return runpy.run_path(str(path if path.exists() else ROOT / "scripts/ci/promote_deploy.py"))


def listed_run(**fields):
    base = {"id": 1, "run_attempt": 1, "run_number": 10, "head_sha": SHA, "head_branch": "main",
            "status": "completed", "conclusion": "success", "event": "push",
            "path": ".github/workflows/ci.yml"}
    return {**base, **fields}


class RunLookupChecks(unittest.TestCase):
    def setUp(self):
        self.helper = PromotionChecks.helper()
        self.requests = []

    def list_runs(self, runs, *, workflow="ci.yml", push_only=True):
        def command(*args):
            self.requests.append(args[2])
            return json.dumps({"workflow_runs": runs})

        with patch.dict(self.helper["successful_run"].__globals__, run=command):
            return self.helper["successful_run"](REPO, workflow, SHA, push_only=push_only)

    def test_listing_success_is_found_without_a_status_filter(self):
        found = self.list_runs([listed_run(id=7)])
        self.assertEqual(found["id"], 7)
        self.assertTrue(self.requests)
        self.assertFalse(any("status=" in request for request in self.requests))

    def test_runs_that_are_not_a_proof_are_ignored(self):
        cases = {
            "failure": {"conclusion": "failure"},
            "cancelled": {"conclusion": "cancelled"},
            "in progress": {"status": "in_progress", "conclusion": None},
            "other SHA": {"head_sha": "c" * 40},
            "other branch": {"head_branch": "feature"},
            "other workflow": {"path": ".github/workflows/publish.yml"},
            "pull request event": {"event": "pull_request"},
        }
        for name, fields in cases.items():
            with self.subTest(name):
                self.assertIsNone(self.list_runs([listed_run(**fields)]))

    def test_publish_lookup_ignores_the_event_field(self):
        publish = listed_run(id=3, event="workflow_dispatch", path=".github/workflows/publish.yml")
        self.assertEqual(self.list_runs([publish], workflow="publish.yml", push_only=False)["id"], 3)

    def test_failed_newer_rerun_does_not_hide_an_older_success(self):
        runs = [listed_run(id=1, run_number=11), listed_run(id=2, run_number=12, conclusion="failure")]
        self.assertEqual(self.list_runs(runs)["id"], 1)

    def test_newest_matching_run_by_run_number_is_used(self):
        runs = [listed_run(id=1, run_number=9), listed_run(id=2, run_number=12),
                listed_run(id=3, run_number=11)]
        self.assertEqual(self.list_runs(runs)["id"], 2)

    def ci_event(self, attempt, *, source_path=".github/workflows/ci.yml"):
        def command(*args):
            self.requests.append(args[2])
            if "/attempts/" in args[2]:
                return json.dumps(attempt)
            return json.dumps({"workflow_runs": []})

        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        event_path = Path(tmp.name) / "event.json"
        event_path.write_text(json.dumps({"workflow_run": {
            "id": 55, "run_attempt": 2, "path": source_path}}))
        env = dict(GITHUB_EVENT_NAME="workflow_run", GITHUB_EVENT_PATH=str(event_path))
        with patch.dict(os.environ, env), \
                patch.dict(self.helper["ci_attempt"].__globals__, run=command), \
                patch.dict(self.helper["successful_run"].__globals__, run=command):
            return self.helper["ci_attempt"](REPO, SHA)

    def test_ci_event_is_its_own_proof_when_the_listing_is_empty(self):
        attempt = {"id": 55, "run_attempt": 2, "head_sha": SHA, "head_branch": "main",
                   "event": "push", "conclusion": "success", "path": ".github/workflows/ci.yml"}
        self.assertEqual(self.ci_event(attempt)["id"], 55)
        self.assertEqual(self.requests, ["repos/mgh3326/factortrail/actions/runs/55/attempts/2"])

    def test_ci_event_attempt_that_does_not_match_stops_with_an_error(self):
        good = {"id": 55, "run_attempt": 2, "head_sha": SHA, "head_branch": "main",
                "event": "push", "conclusion": "success", "path": ".github/workflows/ci.yml"}
        cases = {
            "other SHA": {"head_sha": "c" * 40},
            "pull request event": {"event": "pull_request"},
            "failure": {"conclusion": "failure"},
            "other branch": {"head_branch": "feature"},
        }
        for name, fields in cases.items():
            with self.subTest(name), self.assertRaisesRegex(SystemExit, "triggering CI attempt"):
                self.ci_event({**good, **fields})

    def test_publish_event_does_not_count_as_ci_proof(self):
        self.assertIsNone(self.ci_event({}, source_path=".github/workflows/publish.yml"))
        self.assertTrue(self.requests)
        self.assertTrue(all("/actions/workflows/ci.yml/runs" in request for request in self.requests))


if __name__ == "__main__":
    unittest.main()
