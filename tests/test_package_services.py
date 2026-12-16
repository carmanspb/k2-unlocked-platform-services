"""Verify independent service version selection."""

import importlib.util
import json
from pathlib import Path
import tarfile
import tempfile
import unittest
from unittest.mock import patch

SCRIPT = Path(__file__).resolve().parents[1] / ".github/scripts/package-services.py"
SPEC = importlib.util.spec_from_file_location("package_services", SCRIPT)
PACKAGER = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(PACKAGER)


class ServiceVersionTests(unittest.TestCase):
    def test_print_watch_packages_linked_ijg_notice(self):
        files = PACKAGER.service_files("k2-print-watch")
        licenses = {target: Path(source) for source, target in files.items()
                    if target.startswith("usr/share/licenses/k2-print-watch/")}
        self.assertEqual(set(licenses), {
            "usr/share/licenses/k2-print-watch/ncnn-LICENSE.txt",
            "usr/share/licenses/k2-print-watch/libjpeg-turbo-LICENSE.md",
            "usr/share/licenses/k2-print-watch/libjpeg-turbo-README.ijg",
        })
        self.assertTrue(all(source.is_file() for source in licenses.values()))
        self.assertIn("libjpeg-turbo-README.ijg",
                      licenses["usr/share/licenses/k2-print-watch/libjpeg-turbo-LICENSE.md"].read_text())

    def test_matching_payload_is_reused_and_corrupt_cache_is_rejected(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            cache = root / "cache"
            entry = {"input_sha256": "a" * 64}
            first = root / "first.tar.gz"
            second = root / "second.tar.gz"
            with patch.object(PACKAGER, "build") as build, \
                    patch.object(PACKAGER, "archive", side_effect=lambda _, path: path.write_bytes(b"payload")), \
                    patch.object(PACKAGER, "run", return_value="b" * 40):
                built = PACKAGER.build_payload("k2-network", {}, entry, first, root, cache)
                reused = PACKAGER.build_payload("k2-network", {}, entry, second, root, cache)
                self.assertEqual(build.call_count, 1)
                self.assertEqual(built, reused)
                self.assertEqual(first.read_bytes(), second.read_bytes())
                (cache / "k2-network" / entry["input_sha256"] / "payload.tar.gz").write_bytes(b"bad")
                with self.assertRaisesRegex(ValueError, "checksum mismatch"):
                    PACKAGER.build_payload("k2-network", {}, entry, second, root, cache)

    def test_changed_fingerprint_builds_service_again(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            with patch.object(PACKAGER, "build") as build, \
                    patch.object(PACKAGER, "archive", side_effect=lambda _, path: path.write_bytes(b"payload")), \
                    patch.object(PACKAGER, "run", return_value="b" * 40):
                for digest in ("a" * 64, "c" * 64):
                    PACKAGER.build_payload("k2-network", {}, {"input_sha256": digest},
                                           root / f"{digest}.tar.gz", root, root / "cache")
                self.assertEqual(build.call_count, 2)

    def test_release_includes_unchanged_service_archive_and_identity(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            original = root / "original.tar.gz"
            original.write_bytes(b"verified service archive")
            prior = {"k2-network": {
                "version": "0.1.0", "release_tag": "v0.1.0",
                "asset": "k2-network-v0.1.0-linux-armv7.tar.gz",
                "input_sha256": "unchanged", "source_commit": "a" * 40,
                "sha256": PACKAGER.checksum(original),
            }}
            metadata = root / "metadata.json"
            metadata.write_text(json.dumps({"starting_tag": "v0.1.0"}))

            def download(repo, tag, asset, destination):
                self.assertEqual(tag, "v0.1.0")
                (destination / asset).write_bytes(original.read_bytes())

            output = root / "release"
            with patch.object(PACKAGER, "previous_manifest", return_value=prior), \
                    patch.object(PACKAGER, "reviewed_metadata", return_value=({}, prior)), \
                    patch.object(PACKAGER, "download", side_effect=download), \
                    patch.object(PACKAGER, "add_to_combined"), \
                    patch.object(PACKAGER, "run", return_value="b" * 40), \
                    patch.object(PACKAGER, "archive", side_effect=lambda _, path: path.write_bytes(b"bundle")), \
                    patch.object(PACKAGER, "build") as build:
                PACKAGER.package(output, "v0.2.0", "owner/repo", metadata)
            build.assert_not_called()
            self.assertEqual((output / prior["k2-network"]["asset"]).read_bytes(), original.read_bytes())
            manifest = json.loads((output / "services-manifest.json").read_text())
            self.assertEqual(manifest["services"], prior)

    def test_verified_local_candidate_payload_is_reused_without_release_access(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            baseline = root / 'baseline'
            baseline.mkdir()
            asset = 'k2-network-v0.1.0-alpha.2-linux-armv7.tar.gz'
            original = baseline / asset
            original.write_bytes(b'verified prior draft payload')
            prior = {'k2-network': {'version': '0.1.0-alpha.2', 'release_tag': 'v0.1.0-alpha.2',
                                    'asset': asset, 'input_sha256': 'a' * 64, 'source_commit': 'b' * 40,
                                    'sha256': PACKAGER.checksum(original)}}
            (baseline / 'services-manifest.json').write_text(json.dumps({'schema_version': 1, 'services': prior}))
            metadata = root / 'metadata.json'
            metadata.write_text(json.dumps({'starting_tag': ''}))
            with patch.object(PACKAGER, 'reviewed_metadata', return_value=({}, prior)), \
                    patch.object(PACKAGER, 'download') as download, patch.object(PACKAGER, 'add_to_combined'), \
                    patch.object(PACKAGER, 'run', return_value='c' * 40), patch.object(PACKAGER, 'build') as build, \
                    patch.object(PACKAGER, 'archive', side_effect=lambda _, path: path.write_bytes(b'bundle')):
                PACKAGER.package(root / 'output', 'v0.1.0-alpha.2', 'owner/services', metadata, baseline=baseline)
                download.assert_not_called()
                build.assert_not_called()
            self.assertEqual((root / 'output' / asset).read_bytes(), original.read_bytes())
            manifest = json.loads((root / 'output/services-manifest.json').read_text())
            self.assertEqual(manifest['services'], prior)

    def test_forced_rebuild_of_unchanged_payload_must_reproduce_original_bytes(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            output = root / 'output'
            output.mkdir()
            original = root / 'original'
            original.write_bytes(b'original payload')
            entry = {'asset': 'payload.tar.gz', 'sha256': PACKAGER.checksum(original)}
            def build(service, files, entry, payload, work, cache):
                self.assertIsNone(cache)
                payload.write_bytes(b'original payload')
            with patch.object(PACKAGER, 'build_payload', side_effect=build) as rebuild, \
                    patch.object(PACKAGER, 'download') as download:
                result = PACKAGER.reuse_payload('k2-network', {}, entry, 'owner/services', root, output, None, True)
                self.assertEqual(result.read_bytes(), original.read_bytes())
                rebuild.assert_called_once()
                download.assert_not_called()
            with patch.object(PACKAGER, 'build_payload', side_effect=lambda *args: args[3].write_bytes(b'changed')), \
                    self.assertRaisesRegex(ValueError, 'Unchanged payload checksum'):
                PACKAGER.reuse_payload('k2-network', {}, entry, 'owner/services', root, output, None, True)

    def test_only_changed_service_receives_new_version(self):
        prior = {
            service: {
                "version": "0.1.0",
                "release_tag": "v0.1.0",
                "input_sha256": service,
                "asset": f"{service}-v0.1.0-linux-armv7.tar.gz",
            }
            for service in PACKAGER.SERVICES
        }
        with patch.object(PACKAGER, "run", return_value="go version"), patch.object(
            PACKAGER, "fingerprint", side_effect=lambda service, *_:
            "changed" if service == "k2-network" else service
        ):
            plan = PACKAGER.service_plan("v0.1.1", prior)
        self.assertEqual(set(plan), set(prior) - {"k2-dev-wifi"})
        self.assertEqual(plan["k2-network"]["version"], "0.1.1")
        self.assertEqual(plan["k2-network"]["asset"], "k2-network-v0.1.1-linux-armv7.tar.gz")
        self.assertEqual({name for name in plan if plan[name] != prior[name]}, {"k2-network"})

    def test_developer_wifi_only_in_regular_ci_plan(self):
        with patch.object(PACKAGER, "run", return_value="go version"), patch.object(
            PACKAGER, "fingerprint", return_value="fingerprint"
        ):
            regular = PACKAGER.service_plan("", {})
            release = PACKAGER.service_plan("v0.1.0", {})
        self.assertIn("k2-dev-wifi", regular)
        self.assertNotIn("k2-dev-wifi", release)
        self.assertEqual(set(regular) - {"k2-dev-wifi"}, set(release))

    def test_changed_service_version_is_independent_of_release_tag(self):
        with patch.object(PACKAGER, "SERVICES", {"k2-network": {}, "k2-system": {}}), \
                patch.object(PACKAGER, "run", return_value="go version"), \
                patch.object(PACKAGER, "fingerprint", side_effect=lambda service, *_: service):
            previous = {"k2-system": {"version": "1.0.3", "input_sha256": "k2-system"}}
            plan = PACKAGER.service_plan("v4.0.0", previous, {"k2-network": "1.2.0"})
        self.assertEqual(plan["k2-network"]["version"], "1.2.0")
        self.assertEqual(plan["k2-network"]["release_tag"], "v4.0.0")
        self.assertEqual(plan["k2-system"], previous["k2-system"])

    def test_preparation_replaces_stale_version_map_before_planning(self):
        with tempfile.TemporaryDirectory() as temp:
            metadata = Path(temp) / "metadata.json"
            metadata.write_text(json.dumps({"schema_version": 1, "release_tag": "v4.0.0",
                                           "repository": "owner/repo", "service_versions": {}}))
            with patch.object(PACKAGER, "SERVICES", {"k2-network": {}}), \
                    patch.object(PACKAGER, "run", return_value="go version"), \
                    patch.object(PACKAGER, "fingerprint", return_value="changed"):
                result, plan = PACKAGER.reviewed_metadata(
                    metadata, "v4.0.0", "owner/repo", {}, validate_source=False,
                    service_versions={"k2-network": "1.2.0"})
            self.assertEqual(result["service_versions"], {"k2-network": "1.2.0"})
            self.assertEqual(plan["k2-network"]["version"], "1.2.0")

    def test_invalid_service_version_assignments_fail(self):
        previous = {"k2-network": {"version": "1.0.0", "input_sha256": "prior"}}
        with patch.object(PACKAGER, "SERVICES", {"k2-network": {}}), \
                patch.object(PACKAGER, "run", return_value="go version"), \
                patch.object(PACKAGER, "fingerprint", return_value="changed"):
            for versions in ({}, {"k2-network": "1.0.0"}, {"unknown": "1.2.0"},
                             {"k2-network": "../../1.2.0"}, [], {"k2-network": 123}):
                with self.subTest(versions=versions), self.assertRaises(ValueError):
                    PACKAGER.service_plan("v4.0.0", previous, versions)

    def test_unchanged_service_cannot_receive_new_version(self):
        previous = {"k2-network": {"version": "1.0.0", "input_sha256": "same"}}
        with patch.object(PACKAGER, "SERVICES", {"k2-network": {}}), \
                patch.object(PACKAGER, "run", return_value="go version"), \
                patch.object(PACKAGER, "fingerprint", return_value="same"), \
                self.assertRaisesRegex(ValueError, "Unchanged service"):
            PACKAGER.service_plan("v4.0.0", previous, {"k2-network": "1.1.0"})

    def test_flat_archive_reconstructs_combined_layout(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            payload = root / "payload"
            payload.mkdir()
            files = PACKAGER.service_files("k2-network")
            names = {"k2-network", "k2-network.init", "k2-ssh-prepare.init", "interfaces"}
            for name in names:
                file = payload / name
                file.write_text(name)
                file.chmod(0o755 if name.endswith(".init") or name == "k2-network" else 0o644)
            archive = root / "network.tar.gz"
            with tarfile.open(archive, "w:gz") as stream:
                stream.add(payload, arcname=".")
            combined = root / "combined"
            PACKAGER.add_to_combined("k2-network", files, archive, combined)
            self.assertEqual((combined / "usr/sbin/k2-network").read_text(), "k2-network")
            self.assertEqual((combined / "etc/init.d/k2-ssh-prepare").read_text(), "k2-ssh-prepare.init")
            self.assertEqual((combined / "etc/k2-unlocked/network/interfaces").read_text(), "interfaces")

    def test_nginx_configuration_is_packaged_without_a_binary(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            payload = root / "payload"
            files = PACKAGER.service_files("k2-unlocked-ngnix-config")
            with patch.object(PACKAGER, "run") as go:
                PACKAGER.build("k2-unlocked-ngnix-config", files, payload)
                go.assert_not_called()
            self.assertEqual({p.name for p in payload.iterdir()},
                             {"k2-unlocked.conf", "k2-web.conf", "k2-proxy.conf", "k2-creality-print.conf"})
            archive = root / "nginx.tar.gz"
            with tarfile.open(archive, "w:gz") as stream:
                stream.add(payload, arcname=".")
            combined = root / "combined"
            PACKAGER.add_to_combined("k2-unlocked-ngnix-config", files, archive, combined)
            self.assertEqual((combined / "etc/nginx/http.d/k2-unlocked.conf").read_bytes(),
                             Path("services/k2-unlocked-ngnix-config/k2-unlocked.conf").read_bytes())
            self.assertFalse((combined / "usr/sbin/k2-unlocked-ngnix-config").exists())
