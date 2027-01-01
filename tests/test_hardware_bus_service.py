"""Test the native transport's independently packaged service contract."""
import importlib.util
import json
import os
from pathlib import Path
import socket
import subprocess
import tempfile
import threading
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

    def test_model_uses_real_system_api_and_fails_closed(self):
        for body, expected in [
            ({"result": {"model": "K2Plus"}}, "plus"),
            ({"result": {"model": "K2Pro"}}, "pro"),
            ({"result": {"model": "K2"}}, None),
            ({"error": {"code": "identity_unavailable"}}, None),
            ({"result": {"model": "K2Plus"}, "error": {}}, None),
        ]:
            with self.subTest(body=body), tempfile.TemporaryDirectory() as directory:
                endpoint = str(Path(directory) / "system.sock")
                with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as listener:
                    listener.bind(endpoint)
                    listener.listen()
                    received = []
                    def serve():
                        with listener.accept()[0] as peer:
                            with peer.makefile("rb") as stream:
                                received.append(json.loads(stream.readline()))
                            peer.sendall(json.dumps(body).encode() + b"\n")
                    worker = threading.Thread(target=serve)
                    worker.start()
                    result = subprocess.run(
                        ["sh", "-c", '. "$1"; factory_bus_model "$2"', "test", str(SERVICE), endpoint],
                        capture_output=True, text=True, timeout=5)
                    worker.join(timeout=2)
                    self.assertFalse(worker.is_alive())
                self.assertEqual(received, [{"version": 1, "method": "factory.model"}])
                if expected:
                    self.assertEqual((result.returncode, result.stdout.strip()), (0, expected))
                else:
                    self.assertNotEqual(result.returncode, 0)

    def test_openrc_priority_dependency_and_managed_log_path(self):
        result = subprocess.run([
            "sh", "-c", '. "$1"; need() { printf "need:%s\\n" "$@"; }; before() { printf "before:%s\\n" "$@"; }; use() { :; }; depend; printf "%s\\n" "$command" "$command_user" "$start_stop_daemon_args" "$bus_log_dir"',
            "test", str(SERVICE)], capture_output=True, text=True, check=True)
        self.assertEqual(result.stdout.splitlines(), [
            "need:k2-application-settings", "before:k2-klipper",
            "/usr/sbin/k2-hardware-bus", "klipper:klipper", "--nicelevel -5",
            "/mnt/UDISK/.k2-unlocked/printer_data/logs/hardware-bus"])
        layout = json.loads((ROOT / "services/k2-data-layout/layout-assembled.json").read_text())
        self.assertIn({"path": ".k2-unlocked/printer_data/logs/hardware-bus",
                       "mode": "0750", "user": "klipper", "group": "klipper"},
                      layout["directories"])
