"""Verify canonical release and actual build identity without changing payloads."""

import argparse
from contextlib import chdir
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from unittest.mock import Mock, patch

ROOT = Path(__file__).resolve().parents[1]
SCRIPT = ROOT / ".github/scripts/service-release-identity.py"
SPEC = importlib.util.spec_from_file_location("service_release_identity", SCRIPT)
IDENTITY = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(IDENTITY)
PACKAGER_SPEC = importlib.util.spec_from_file_location(
    "package_services", ROOT / ".github/scripts/package-services.py")
PACKAGER = importlib.util.module_from_spec(PACKAGER_SPEC)
PACKAGER_SPEC.loader.exec_module(PACKAGER)


def git(*args):
    return subprocess.check_output(["git", *args], text=True,
                                   stderr=subprocess.DEVNULL).strip()


def fixture():
    git("init", "-b", "main")
    git("config", "user.email", "fixture@example.invalid")
    git("config", "user.name", "Fixture")


def write(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(value)


def commit(message):
    git("add", ".")
    git("commit", "-m", message)
    return git("rev-parse", "HEAD")


class ServiceReleaseIdentityTests(unittest.TestCase):
    def test_exact_run_and_runtime_equivalence_are_required(self):
        with tempfile.TemporaryDirectory() as temp, chdir(temp):
            root = Path(temp)
            fixture()
            write(root / "services/input", "runtime")
            write(root / ".github/workflows/release.yml", "old")
            canonical = commit("canonical payload")
            write(root / ".github/workflows/release.yml", "new")
            actual = commit("CI workflow only")
            receipt = root / "receipt.json"
            record = {"schema_version": 1, "repository": "owner/services", "run_id": 7,
                      "channel": "stable", "source_branch": "main", "source_commit": canonical,
                      "selected_source_commit": actual, "workflow_commit": actual, "workflow_ref": "main"}
            receipt.write_text(json.dumps(record))
            verifier = Mock()
            with patch.dict(os.environ, {"GITHUB_RUN_ID": "7", "GITHUB_SHA": actual,
                                         "GITHUB_REF_NAME": "main"}), \
                    patch.object(IDENTITY.runpy, "run_path", return_value={"verify_receipt": verifier}):
                self.assertEqual(IDENTITY.verified_source(receipt, root, "owner/services"), (canonical, actual))
                verifier.assert_called_once_with(record)
                receipt.write_text(json.dumps(dict(record, run_id=8)))
                with self.assertRaisesRegex(ValueError, "current run or checkout"):
                    IDENTITY.verified_source(receipt, root, "owner/services")
                receipt.write_text(json.dumps(record))
                verifier.side_effect = ValueError("unverified receipt")
                with self.assertRaisesRegex(ValueError, "unverified receipt"):
                    IDENTITY.verified_source(receipt, root, "owner/services")
                verifier.side_effect = None
                write(root / "services/input", "dirty runtime")
                with self.assertRaises(subprocess.CalledProcessError):
                    IDENTITY.verified_source(receipt, root, "owner/services")
            changed = commit("runtime change")
            receipt.write_text(json.dumps(dict(record, workflow_commit=changed, selected_source_commit=changed)))
            with patch.dict(os.environ, {"GITHUB_RUN_ID": "7", "GITHUB_SHA": changed,
                                         "GITHUB_REF_NAME": "main"}), \
                    patch.object(IDENTITY.runpy, "run_path", return_value={"verify_receipt": verifier}):
                with self.assertRaises(subprocess.CalledProcessError):
                    IDENTITY.verified_source(receipt, root, "owner/services")

    def test_fresh_identity_and_unchanged_service_history(self):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "services-manifest.json"
            canonical, actual = "a" * 40, "b" * 40
            prior = {"unchanged": {"source_commit": "c" * 40, "release_tag": "v1.0.0"}}
            manifest = {"schema_version": 1, "source_commit": actual, "release_tag": "v1.1.0",
                        "services": dict(prior, changed={"source_commit": actual, "release_tag": "v1.1.0"})}
            path.write_text(json.dumps(manifest))
            IDENTITY.canonical_manifest(path, prior, canonical, actual, "v1.1.0")
            result = json.loads(path.read_text())
            self.assertEqual(result["services"]["unchanged"], prior["unchanged"])
            self.assertEqual(result["source_commit"], canonical)
            self.assertEqual(result["selected_source_commit"], actual)
            self.assertEqual(result["services"]["changed"]["source_commit"], canonical)
            self.assertEqual(result["services"]["changed"]["selected_source_commit"], actual)
            manifest["services"]["changed"]["source_commit"] = "0" * 40
            path.write_text(json.dumps(manifest))
            with self.assertRaisesRegex(ValueError, "Unexpected newly built"):
                IDENTITY.canonical_manifest(path, prior, canonical, actual, "v1.1.0")

    def test_real_config_payload_bytes_and_fingerprint_unchanged(self):
        with tempfile.TemporaryDirectory() as temp, chdir(temp):
            root = Path(temp)
            fixture()
            service = "k2-unlocked-ngnix-config"
            original = ROOT / ".github/scripts/package-services.py"
            target = root / ".github/scripts/package-services.py"
            target.parent.mkdir(parents=True)
            shutil.copyfile(original, target)
            files = PACKAGER.service_files(service)
            for name in files:
                path = root / name
                path.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(ROOT / name, path)
            canonical = commit("canonical package inputs")
            write(root / ".github/workflows/release.yml", "CI-only revision")
            actual = commit("CI workflow update")
            # Real packager implementation, limited to one config-only service
            # to avoid running unrelated cross-compiler builds in host unit tests.
            spec = importlib.util.spec_from_file_location("fixture_packager", target)
            packager = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(packager)
            baseline = root / "baseline"
            baseline.mkdir()
            (baseline / "services-manifest.json").write_text(json.dumps({"schema_version": 1, "services": {}}))
            metadata = root / "release-metadata.json"
            version = "1.0.0"
            tag = f"v{version}"
            args = argparse.Namespace(output=root / "adapted", tag=tag, repo="owner/services",
                                      baseline=baseline, metadata=metadata, prepare=False,
                                      service_versions=None, force_rebuild=False)
            with patch.object(packager, "SERVICES", {service: files}):
                proposed = packager.service_plan(tag, {}, {service: version})
                content = {"schema_version": 1, "commit": canonical, "release_tag": tag,
                           "repository": args.repo, "starting_tag": "", "services": proposed,
                           "service_versions": {service: version}}
                metadata.write_text(json.dumps(content))
                original_run = subprocess.run

                def run(command, **kwargs):
                    if isinstance(command, list) and ".github/scripts/package-services.py" in command:
                        metadata_path = Path(command[command.index("--metadata") + 1])
                        self.assertEqual(json.loads(metadata_path.read_text())["commit"], actual)
                        packager.package(args.output, tag, args.repo, metadata_path, baseline=baseline)
                    else:
                        return original_run(command, **kwargs)

                with patch.object(IDENTITY.subprocess, "run", side_effect=run):
                    IDENTITY.package(args, canonical, actual)
                # Same package script and inputs at canonical commit: exact
                # fingerprint and both individual and combined archive bytes.
                git("checkout", "--detach", canonical)
                self.assertEqual(packager.service_plan(tag, {}, {service: version}), proposed)
                direct = root / "direct"
                packager.package(direct, tag, args.repo, metadata, baseline=baseline)
                self.assertEqual(json.loads(metadata.read_text()), content)
                for filename in (proposed[service]["asset"], "k2-platform-services-linux-armv7.tar.gz"):
                    self.assertEqual(hashlib.sha256((direct / filename).read_bytes()).hexdigest(),
                                     hashlib.sha256((args.output / filename).read_bytes()).hexdigest())
                result = json.loads((args.output / "services-manifest.json").read_text())
                self.assertEqual(result["source_commit"], canonical)
                self.assertEqual(result["selected_source_commit"], actual)
                self.assertEqual(result["services"][service]["source_commit"], canonical)
                self.assertEqual(result["services"][service]["selected_source_commit"], actual)


if __name__ == "__main__":
    unittest.main()
