"""Keep Service release tags canonical while recording the actual build checkout."""

import argparse
import json
import os
from pathlib import Path
import runpy
import subprocess
import sys
import tempfile


def git(*args):
    return subprocess.check_output(["git", *args], text=True).strip()


def verified_source(receipt, tooling, repository):
    record = json.loads(receipt.read_text())
    actual = git("rev-parse", "HEAD")
    if (record.get("repository") != repository or record.get("selected_source_commit") != actual
            or record.get("run_id") != int(os.environ["GITHUB_RUN_ID"])
            or record.get("workflow_commit") != os.environ["GITHUB_SHA"]
            or record.get("workflow_ref") != os.environ["GITHUB_REF_NAME"]):
        raise ValueError("Release source receipt differs from the current run or checkout")
    resolver = runpy.run_path(str(tooling / ".github/actions/release-source/resolve.py"))
    resolver["verify_receipt"](record)
    canonical = record["source_commit"]
    # The shared verifier proves the reviewed CI-only delta. Independently
    # verify the fingerprinted build recipe and runtime inputs are unchanged.
    subprocess.run(["git", "merge-base", "--is-ancestor", canonical, actual], check=True)
    subprocess.run(["git", "diff", "--quiet", canonical, actual, "--",
                    "services", "internal", "openrc", "go.mod", "go.sum",
                    ".github/scripts/package-services.py"], check=True)
    subprocess.run(["git", "diff", "--quiet", "HEAD", "--",
                    "services", "internal", "openrc", "go.mod", "go.sum",
                    ".github/scripts/package-services.py"], check=True)
    return canonical, actual


def canonical_manifest(path, baseline, canonical, actual, tag):
    manifest = json.loads(path.read_text())
    if (manifest.get("schema_version") != 1 or manifest.get("source_commit") != actual
            or manifest.get("release_tag") != tag):
        raise ValueError("Packaged release differs from the selected checkout")
    for name, entry in manifest["services"].items():
        if entry == baseline.get(name):
            continue
        if entry.get("source_commit") != actual or entry.get("release_tag") != tag:
            raise ValueError(f"Unexpected newly built service identity: {name}")
        entry["source_commit"] = canonical
        entry["selected_source_commit"] = actual
    manifest["source_commit"] = canonical
    manifest["selected_source_commit"] = actual
    path.write_text(json.dumps(manifest, indent=2, sort_keys=True) + "\n")


def package(args, canonical, actual):
    metadata = json.loads(args.metadata.read_text())
    if metadata.get("commit") != canonical:
        raise ValueError("Release metadata differs from the canonical source receipt")
    command = [sys.executable, ".github/scripts/package-services.py", str(args.output),
               "--tag", args.tag, "--repo", args.repo, "--baseline", str(args.baseline)]
    if args.prepare:
        subprocess.run(command + ["--prepare", "--metadata", str(args.metadata),
                                  "--service-versions", str(args.service_versions)], check=True)
        if json.loads(args.metadata.read_text()).get("commit") != canonical:
            raise ValueError("Packager changed the canonical metadata source")
        return

    # The legacy packager checks its metadata commit against the complete HEAD
    # tree. Use a private build-only copy naming that exact checkout; preserve
    # the canonical public metadata and normalize only the manifest identity.
    # Build inputs, fingerprinting, reuse, SHA-256 checks and payloads are untouched.
    baseline = json.loads((args.baseline / "services-manifest.json").read_text())["services"]
    with tempfile.TemporaryDirectory() as work:
        selected_metadata = Path(work) / "release-metadata.json"
        selected_metadata.write_text(json.dumps(dict(metadata, commit=actual)) + "\n")
        command.extend(["--metadata", str(selected_metadata)])
        if args.force_rebuild:
            command.append("--force-rebuild")
        subprocess.run(command, check=True)
    canonical_manifest(args.output / "services-manifest.json", baseline, canonical, actual, args.tag)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path)
    parser.add_argument("--tag", required=True)
    parser.add_argument("--repo", required=True)
    parser.add_argument("--metadata", required=True, type=Path)
    parser.add_argument("--baseline", required=True, type=Path)
    parser.add_argument("--source-receipt", required=True, type=Path)
    parser.add_argument("--source-tooling", required=True, type=Path)
    parser.add_argument("--prepare", action="store_true")
    parser.add_argument("--service-versions", type=Path)
    parser.add_argument("--force-rebuild", action="store_true")
    args = parser.parse_args()
    if args.prepare and not args.service_versions:
        parser.error("Preparation requires the service version plan")
    canonical, actual = verified_source(args.source_receipt, args.source_tooling, args.repo)
    package(args, canonical, actual)


if __name__ == "__main__":
    main()
