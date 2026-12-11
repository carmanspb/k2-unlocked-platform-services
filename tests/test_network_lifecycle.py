"""Check network preparation dependencies without changing host services."""
from pathlib import Path
import subprocess
import unittest

ROOT = Path(__file__).resolve().parents[1]


class NetworkLifecycle(unittest.TestCase):
    def test_system_api_is_ordering_only_and_storage_stays_required(self):
        source = (ROOT / 'openrc/k2-network/init').read_text()
        helpers = '''
need() { printf 'need %s\\n' "$*"; }
after() { printf 'after %s\\n' "$*"; }
before() { printf 'before %s\\n' "$*"; }
'''
        for setting in ('', 'wifi_enabled=true', 'persistent_profile=true', 'ssh_enabled=true'):
            result = subprocess.run(['sh', '-ec', source+'\n'+helpers+'\n'+setting+'\ndepend'],
                                    capture_output=True, text=True, check=True)
            lines = result.stdout.splitlines()
            self.assertIn('after k2-system', lines)
            self.assertNotIn('need k2-system', lines)
            self.assertIn('before networking dropbear', lines)
            self.assertEqual('need k2-data-layout' in lines, bool(setting))
