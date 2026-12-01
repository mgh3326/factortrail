#!/usr/bin/env python3
"""Promote a published Factortrail digest after its exact main CI run passes."""

import fnmatch
import json
import os
from pathlib import Path
import re
import subprocess
import time

import yaml


SHA = re.compile(r"[0-9a-f]{40}")
DIGEST = re.compile(r"sha256:[0-9a-f]{64}")
REVISION_LABEL = "org.opencontainers.image.revision"
POLICY = ".mergewake/policy.yaml"


def run(*args):
    return subprocess.check_output(args, text=True).strip()


def ancestor(older, newer):
    result = subprocess.run(["git", "merge-base", "--is-ancestor", older, newer])
    if result.returncode not in (0, 1):
        result.check_returncode()
    return result.returncode == 0


def wait_for_ci(repo, sha):
    endpoint = f"repos/{repo}/actions/workflows/ci.yml/runs?head_sha={sha}&branch=main&event=push&per_page=1"
    deadline = time.monotonic() + 15 * 60
    while time.monotonic() < deadline:
        runs = json.loads(run("gh", "api", endpoint))["workflow_runs"]
        if runs and runs[0]["status"] == "completed":
            ci = runs[0]
            if ci["head_sha"] == sha and ci["conclusion"] == "success":
                return
            raise SystemExit(f"Main CI did not pass for {sha}: {ci['conclusion']}")
        time.sleep(15)
    raise SystemExit(f"Main CI did not finish within 15 minutes for {sha}")


def inspect(ref, field):
    return json.loads(run("docker", "buildx", "imagetools", "inspect", ref,
                          "--format", "{{json ." + field + "}}"))


def pin(image, manifest):
    digest = manifest["digest"]
    if not DIGEST.fullmatch(digest):
        raise SystemExit("Invalid registry manifest digest")
    return f"{image}@{digest}"


def image_revision(image, manifest):
    pinned = pin(image, manifest)
    children = manifest.get("manifests")
    refs = [pinned] if children is None else [
        pin(image, child) for child in children
        if child.get("annotations", {}).get("vnd.docker.reference.type") != "attestation-manifest"
    ]
    revisions = {
        inspect(ref, "Image")["config"].get("Labels", {}).get(REVISION_LABEL, "")
        for ref in refs
    }
    if len(revisions) != 1 or not SHA.fullmatch(next(iter(revisions))):
        raise SystemExit("Runnable images must agree on one full OCI revision")
    return revisions.pop()


def deploy_manifest(tag):
    # Only a missing manifest is a bootstrap. Registry and credential errors fail closed.
    result = subprocess.run(
        ["docker", "buildx", "imagetools", "inspect", tag, "--format", "{{json .Manifest}}"],
        capture_output=True, text=True,
    )
    if result.returncode == 0:
        return json.loads(result.stdout)
    if "manifest unknown" in result.stderr.lower() or result.stderr.strip().endswith(f"{tag}: not found"):
        return None
    raise SystemExit(result.stderr.strip())


def matches(pattern, path):
    """Match mergewake path globs, with ** crossing directory boundaries."""
    def walk(parts, names):
        if not parts:
            return not names
        if parts[0] == "**":
            return walk(parts[1:], names) or (bool(names) and walk(parts, names[1:]))
        return (bool(names) and fnmatch.fnmatchcase(names[0], parts[0])
                and walk(parts[1:], names[1:]))

    return walk(pattern.replace("[^", "[!").split("/"), path.split("/"))


def review_range(previous, sha):
    if not previous:
        return ["The deploy tag has no initial image."]
    if not ancestor(previous, sha):
        raise SystemExit("Deployed revision is outside the candidate's history")
    policy = yaml.safe_load(run("git", "show", f"{previous}:{POLICY}"))
    rules = policy["deploy_approval"]
    if not isinstance(rules, list):
        raise SystemExit("deploy_approval must be a list")
    patterns = []
    for rule in rules:
        paths = rule["paths"]
        if not isinstance(paths, list) or not paths or not all(
            isinstance(path, str) and path and all(
                part not in ("", ".", "..") for part in path.split("/")
            ) and "\\" not in path for path in paths
        ):
            raise SystemExit("Invalid deploy_approval paths")
        patterns.extend(paths)
    # Disabling rename detection lists both names of a moved file independently.
    changed = subprocess.check_output(
        ["git", "diff", "--name-only", "--no-renames", "-z", previous, sha, "--"]
    )
    return [
        f"Approval required for {path!r}."
        for path in map(os.fsdecode, changed.split(b"\0")[:-1])
        if any(matches(pattern, path) for pattern in patterns)
    ]


def summary(message):
    print(message)
    with Path(os.environ["GITHUB_STEP_SUMMARY"]).open("a", encoding="utf-8") as handle:
        handle.write(message + "\n")


def main():
    repo = os.environ["GITHUB_REPOSITORY"]
    image = f"ghcr.io/{repo.lower()}"
    tag = f"{image}:deploy"
    sha = os.environ["PROMOTE_SHA"]
    approval = os.environ.get("APPROVAL_REF", "")
    if not SHA.fullmatch(sha) or not ancestor(sha, "HEAD"):
        raise SystemExit("Expected a full SHA in main history")
    if os.environ["GITHUB_EVENT_NAME"] == "workflow_dispatch":
        if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9/_.:#-]{2,199}", approval):
            raise SystemExit("Expected a valid approval decision reference")
    elif approval:
        raise SystemExit("Approval is accepted only on manual dispatch")

    wait_for_ci(repo, sha)
    candidate = inspect(f"{image}:sha-{sha}", "Manifest")
    pinned = pin(image, candidate)
    if image_revision(image, candidate) != sha:
        raise SystemExit("Published image OCI revision does not match the candidate")

    deployed = deploy_manifest(tag)
    previous = image_revision(image, deployed) if deployed else None
    if previous and ancestor(sha, previous):
        summary(f"Deploy already carries {previous}. Candidate {sha} requires no promotion.")
        return

    holds = review_range(previous, sha)
    if holds:
        summary("\n".join(holds))
        if not approval:
            summary(
                f"Promotion held for `{sha}`. Dispatch `promote-deploy.yml` from main "
                f"with `promote_sha={sha}` and the recorded `approval_ref`."
            )
            return

    if deploy_manifest(tag) != deployed:
        raise SystemExit("Deploy changed during approval checks. Retry to review the new range.")
    run("docker", "buildx", "imagetools", "create", "--prefer-index=false", "--tag", tag, pinned)
    if pin(image, inspect(tag, "Manifest")) != pinned:
        raise SystemExit("Deploy does not point to the verified digest after promotion")
    reference = f" with approval `{approval}`" if approval else ""
    summary(f"Promoted `{sha}` to `deploy` at `{pinned}`{reference}.")


if __name__ == "__main__":
    main()
