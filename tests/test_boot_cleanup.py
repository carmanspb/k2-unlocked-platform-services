# SPDX-License-Identifier: GPL-3.0-only
"""Exercise the OpenRC wrapper without a bootloader or printer."""

import os
from pathlib import Path
import subprocess
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[1]


class BootCleanupTest(unittest.TestCase):
    def test_uses_localmount_and_reports_selector_status(self):
        source = (ROOT / "openrc/k2-boot-cleanup/init").read_text()
        with tempfile.TemporaryDirectory() as directory:
            selector = Path(directory) / "boot-selection"
            selector.write_text('#!/bin/sh\nprintf "%s\\n" "$@"\nexit "$CLEANUP_STATUS"\n')
            selector.chmod(0o755)
            for status in (0, 1):
                with self.subTest(status=status):
                    script = source.replace("/usr/sbin/k2-boot-cleanup", str(selector))
                    script += """
need() { printf 'need %s\\n' "$@"; }
ebegin() { :; }
eend() { return "$1"; }
depend
start
"""
                    result = subprocess.run(
                        ["sh", "-c", script], capture_output=True, text=True,
                        env=dict(os.environ, CLEANUP_STATUS=str(status)),
                    )
                    self.assertEqual(result.stdout.splitlines(), ["need localmount", ""])
                    self.assertEqual(result.returncode, status)
