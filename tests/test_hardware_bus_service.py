"""Test the native transport's independently packaged service contract."""
import importlib.util
import json
from pathlib import Path
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
SERVICE = ROOT / "openrc/k2-hardware-bus/init"
SPEC = importlib.util.spec_from_file_location("package_services", ROOT / ".github/scripts/package-services.py")
PACKAGER = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(PACKAGER)


class HardwareBusServiceTests(unittest.TestCase):
    def test_service_payload_has_no_binary_or_client(self):
        self.assertEqual(PACKAGER.service_files("k2-hardware-bus"), {
            "openrc/k2-hardware-bus/init": "etc/init.d/k2-hardware-bus",
            "services/k2-hardware-bus/recovery-v1.conf": "etc/k2-unlocked/hardware-bus/recovery-v1.conf",
            "services/k2-hardware-bus/readiness-v1.conf": "etc/k2-unlocked/hardware-bus/readiness-v1.conf",
        })
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            payload = root / "payload"
            archive = root / "service.tar.gz"
            combined = root / "combined"
            files = PACKAGER.service_files("k2-hardware-bus")
            PACKAGER.build("k2-hardware-bus", files, payload)
            PACKAGER.archive(payload, archive)
            PACKAGER.add_to_combined("k2-hardware-bus", files, archive, combined)
            paths = {str(p.relative_to(combined)) for p in combined.rglob("*") if p.is_file()}
            self.assertEqual(paths, set(files.values()))
            self.assertEqual((combined / "etc/init.d/k2-hardware-bus").stat().st_mode & 0o777, 0o755)
            policy=combined / "etc/k2-unlocked/hardware-bus/readiness-v1.conf"
            self.assertEqual(policy.read_text(), "version=1\nmotor_xy_driver_ready_ms=1000\ncfs_topology_ready_ms=60000\n")
            self.assertEqual(policy.stat().st_mode & 0o777, 0o644)

    def test_service_starts_generic_transport_and_uses_openrc_notification(self):
        result = subprocess.run([
            "sh", "-c",
            '. "$1"; checkpath() { printf "%s\n" "$*"; }; '
            'start_pre; printf "%s\n" "$command_args" "$notify"; '
            'if command -v start_post >/dev/null; then exit 1; fi',
            "test", str(SERVICE)
        ], capture_output=True, text=True, check=True)
        self.assertEqual(result.stdout.splitlines(), [
            "--directory --mode 0700 --owner klipper:klipper /run/k2-hardware-bus",
            "--serve /dev/ttyS5 /run/k2-hardware-bus/control.sock "
            "--policy /etc/k2-unlocked/hardware-bus/recovery-v1.conf "
            "--readiness-policy /etc/k2-unlocked/hardware-bus/readiness-v1.conf "
            "--ready-fd 3 --log-file /mnt/UDISK/.k2-unlocked/printer_data/logs/hardware-bus/k2-hardware-bus.log",
            "fd:3",
        ])

    def test_openrc_priority_dependency_and_managed_log_path(self):
        result = subprocess.run([
            "sh", "-c", '. "$1"; need() { printf "need:%s\\n" "$@"; }; before() { printf "before:%s\\n" "$@"; }; use() { :; }; depend; printf "%s\\n" "$command" "$command_user" "$start_stop_daemon_args" "$bus_log_dir" "$notify"',
            "test", str(SERVICE)], capture_output=True, text=True, check=True)
        self.assertEqual(result.stdout.splitlines(), [
            "need:k2-application-settings",
            "/usr/sbin/k2-hardware-bus", "klipper:klipper", "--nicelevel -5",
            "/mnt/UDISK/.k2-unlocked/printer_data/logs/hardware-bus", "fd:3"])
        layout = json.loads((ROOT / "services/k2-data-layout/layout-assembled.json").read_text())
        self.assertIn({"path": ".k2-unlocked/printer_data/logs/hardware-bus",
                       "mode": "0750", "user": "klipper", "group": "klipper"},
                      layout["directories"])
