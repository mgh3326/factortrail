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


if __name__ == "__main__":
    unittest.main()
