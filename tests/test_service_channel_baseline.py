"""Verify same-channel service history before read-only preparation consumes it."""

import hashlib
import importlib.util
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

SCRIPT = Path(__file__).resolve().parents[1] / '.github/scripts/service-channel-baseline.py'
SPEC = importlib.util.spec_from_file_location('service_channel_baseline', SCRIPT)
BASELINE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(BASELINE)


def release(number, channel='alpha'):
    tag = f'v0.1.0-{channel}.{number}'
    entries = {}
    for service, version in [('k2-network', '0.1.0-alpha.1'), ('k2-system', f'0.1.0-{channel}.{number}')]:
        entries[service] = {'version': version, 'release_tag': f'v{version}',
                            'asset': f'{service}-v{version}-linux-armv7.tar.gz',
                            'source_commit': 'a' * 40, 'input_sha256': hashlib.sha256((service + ' inputs').encode()).hexdigest(),
                            'sha256': hashlib.sha256(service.encode()).hexdigest()}
    manifest = {'schema_version': 1, 'release_tag': tag, 'source_commit': 'b' * 40, 'services': entries}
    return {'id': number, 'tag_name': tag, 'draft': True, 'target_commitish': 'b' * 40,
            'assets': [{'name': 'services-manifest.json'}], 'manifest': manifest}


class ChannelBaselineTests(unittest.TestCase):
    def setUp(self):
        self.packager = {'SERVICES': {'k2-network': {}, 'k2-system': {}, 'k2-dev-wifi': {}},
                         'run': lambda *args: 'pinned compiler', 'service_files': lambda service: {},
                         'fingerprint': lambda service, files, compiler: hashlib.sha256((service + ' inputs').encode()).hexdigest()}

    def download(self, repository, selected, name, folder):
        path = folder / name
        if name == 'services-manifest.json':
            path.write_text(json.dumps(selected['manifest']))
        else:
            service = next(name for name, entry in selected['manifest']['services'].items() if entry['asset'] == path.name)
            path.write_bytes(service.encode())
        return path

    def test_draft_baseline_preserves_independent_counters_and_payloads(self):
        with tempfile.TemporaryDirectory() as temp, patch.object(BASELINE, 'releases', return_value=[release(1), release(2)]), \
                patch.object(BASELINE, 'download', side_effect=self.download):
            folder = Path(temp) / 'baseline'
            previous = BASELINE.collect('owner/services', 'c' * 40, 'alpha', folder, self.packager, lambda *args: True)
            self.assertEqual(previous['release_tag'], 'v0.1.0-alpha.2')
            self.assertTrue(BASELINE.unchanged(previous, self.packager))
            history = json.loads((folder / 'history.json').read_text())
            self.assertEqual([entry['version'] for entry in history['k2-system']], ['0.1.0-alpha.1', '0.1.0-alpha.2'])
            network = previous['services']['k2-network']
            self.assertEqual(network['version'], '0.1.0-alpha.1')
            self.assertEqual((folder / network['asset']).read_bytes(), b'k2-network')

    def test_alpha_and_beta_counters_and_stable_baselines_remain_separate(self):
        self.assertIsNone(BASELINE.release_key(release(1, 'beta'), 'alpha'))
        self.assertIsNone(BASELINE.release_key(release(1), 'stable'))
        self.assertLess(BASELINE.release_key(release(1), 'alpha'), BASELINE.release_key(release(2), 'alpha'))
        stable = {'tag_name': 'v0.1.0'}
        self.assertGreater(BASELINE.release_key(stable, 'alpha'), BASELINE.release_key(release(9), 'alpha'))

    def test_draft_must_target_the_exact_recorded_source(self):
        selected = release(1)
        selected['target_commitish'] = 'develop'
        with tempfile.TemporaryDirectory() as temp, patch.object(BASELINE, 'download', side_effect=self.download), \
                self.assertRaisesRegex(ValueError, 'exact source'):
            BASELINE.read_manifest('owner/services', selected, 'c' * 40, Path(temp), lambda *args: True)

    def test_payload_checksum_failure_stops_baseline_consumption(self):
        selected = release(1)
        selected['manifest']['services']['k2-network']['sha256'] = '0' * 64
        with tempfile.TemporaryDirectory() as temp, patch.object(BASELINE, 'releases', return_value=[selected]), \
                patch.object(BASELINE, 'download', side_effect=self.download), \
                self.assertRaisesRegex(ValueError, 'payload checksum'):
            BASELINE.collect('owner/services', 'c' * 40, 'alpha', Path(temp) / 'baseline', self.packager, lambda *args: True)

    def test_changed_inputs_require_a_release_even_without_new_stable_tags(self):
        previous = release(1)['manifest']
        self.packager['fingerprint'] = lambda *args: 'f' * 64
        self.assertFalse(BASELINE.unchanged(previous, self.packager))

    def test_incompatible_source_history_cannot_supply_a_baseline(self):
        with tempfile.TemporaryDirectory() as temp, patch.object(BASELINE, 'releases', return_value=[release(1)]), \
                patch.object(BASELINE, 'download', side_effect=self.download):
            previous = BASELINE.collect('owner/services', 'c' * 40, 'alpha', Path(temp) / 'baseline', self.packager,
                                        lambda *args: False)
            self.assertEqual(previous['services'], {})
            self.assertFalse(BASELINE.unchanged(previous, self.packager))
