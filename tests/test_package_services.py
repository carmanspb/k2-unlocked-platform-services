"""Verify independent service version selection."""

import importlib.util
from pathlib import Path
import unittest
from unittest.mock import patch

SCRIPT = Path(__file__).resolve().parents[1] / ".github/scripts/package-services.py"
SPEC = importlib.util.spec_from_file_location("package_services", SCRIPT)
PACKAGER = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(PACKAGER)


class ServiceVersionTests(unittest.TestCase):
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
