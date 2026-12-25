"""Verify explicit service baselines and per-service build path selection."""

import json
from pathlib import Path
import runpy
import unittest
from unittest.mock import patch

SCRIPT = Path(__file__).resolve().parents[1] / '.github/scripts/service-version-inputs.py'
MODULE = runpy.run_path(str(SCRIPT))
MATRIX = MODULE['matrix']
GLOBALS = MATRIX.__globals__


class ServiceVersionInputTests(unittest.TestCase):
    def setUp(self):
        self.packager = {
            'SERVICES': {'k2-network': {}, 'k2-system': {}, 'k2-dev-wifi': {}},
            'service_files': lambda service: {},
            'input_paths': lambda service, files: {Path('services') / service / 'main.go'},
        }

    def test_recorder_has_its_own_initial_version_and_dependency_paths(self):
        packager = MODULE["PACKAGER"]
        self.assertIn("k2-timelapse", packager["SERVICES"])
        versions = {name: "2.3.4" for name in packager["SERVICES"]
                    if name not in {"k2-dev-wifi", "k2-timelapse"}}
        original = GLOBALS["subprocess"].check_output

        def isolated_tags(args, **kwargs):
            return "" if args[0] == "git" else original(args, **kwargs)

        with patch("subprocess.check_output", side_effect=isolated_tags):
            rows = {r["service"]: r for r in MATRIX({}, versions)["include"]}
        recorder = rows["k2-timelapse"]
        self.assertEqual(recorder["initial_version"], "1.0.0")
        self.assertEqual(rows["k2-print-watch"]["initial_version"], "2.3.4")
        paths = recorder["paths"].split()
        self.assertIn("services/k2-timelapse", paths)
        self.assertIn("openrc/k2-timelapse", paths)
        self.assertIn("internal/moonraker", paths)
        self.assertNotIn("services/k2-print-watch", paths)

    def test_initial_versions_require_explicit_owner_values(self):
        with patch.dict(GLOBALS, PACKAGER=self.packager), \
                patch('subprocess.check_output', return_value=''):
            with self.assertRaisesRegex(ValueError, 'initial version'):
                MATRIX({})
            result = MATRIX({'k2-network': '1.2.0', 'k2-system': '1.0.3'})
        self.assertEqual(result['include'][0]['service'], 'k2-network')
        self.assertEqual(result['include'][0]['initial_version'], '1.2.0')
        self.assertEqual(set(result['include'][0]['paths'].split()),
                         {'services/k2-network', 'openrc/k2-network',
                          ':(exclude)**/*_test.go', ':(exclude)**/*.md'})
        self.assertEqual(len(result['include']), 2)

    def test_existing_namespace_tags_select_calculator(self):
        with patch.dict(GLOBALS, PACKAGER=self.packager), \
                patch('subprocess.check_output', return_value='v1.2.0-k2-network\nv1.0.3-k2-system\n'):
            result = MATRIX({})
            self.assertTrue(all(row['initial_version'] == '' for row in result['include']))
            with self.assertRaisesRegex(ValueError, 'already has a stable or prerelease baseline'):
                MATRIX({'k2-network': '2.0.0'})

    def test_persistent_defaults_only_seed_services_without_stable_tags(self):
        defaults = {'k2-network': '1.2.0', 'k2-system': '1.0.3'}
        with patch.dict(GLOBALS, PACKAGER=self.packager), \
                patch('subprocess.check_output', return_value='v1.2.0-k2-network\n'):
            records = MATRIX({}, defaults)['include']
            self.assertEqual(records[0]['initial_version'], '')
            self.assertEqual(records[1]['initial_version'], '1.0.3')
            records = MATRIX({'k2-system': '2.0.0'}, defaults)['include']
            self.assertEqual(records[1]['initial_version'], '2.0.0')

    def test_aggregate_and_candidate_tags_do_not_seed_service_versions(self):
        with patch.dict(GLOBALS, PACKAGER=self.packager), \
                patch('subprocess.check_output', return_value='v1.2.0\nv1.2.0-alpha.1-k2-network\n'):
            with self.assertRaisesRegex(ValueError, 'initial version'):
                MATRIX({})

    def test_verified_candidate_preserves_unchanged_versions_and_independent_counters(self):
        self.packager.update(fingerprint=lambda *args: 'a' * 64, run=lambda *args: 'pinned compiler')
        baseline = {service: {'version': '0.1.0-alpha.2', 'input_sha256': 'a' * 64}
                    for service in ('k2-network', 'k2-system')}
        history = {'k2-network': [{'version': '0.1.0-alpha.1', 'source_commit': 'a' * 40}, {'version': '0.1.0-alpha.2', 'source_commit': 'b' * 40}]}
        with patch.dict(GLOBALS, PACKAGER=self.packager), patch('subprocess.check_output', return_value=''):
            records = MATRIX({}, baseline=baseline, history=history)['include']
            self.assertEqual(records[0]['reuse_version'], '0.1.0-alpha.2')
            self.assertEqual(records[0]['initial_version'], '')
            self.assertEqual(records[0]['bootstrap_version'], '0.1.0')
            self.assertEqual(records[0]['bootstrap_source'], 'b' * 40)
            self.assertEqual(records[0]['history_names'], ['v0.1.0-alpha.1-k2-network', 'v0.1.0-alpha.2-k2-network'])
            self.packager['fingerprint'] = lambda *args: 'b' * 64
            records = MATRIX({}, baseline=baseline, history=history)['include']
            self.assertEqual(records[0]['reuse_version'], '')
            self.assertEqual(records[0]['history_names'][-1], 'v0.1.0-alpha.2-k2-network')

    def test_invalid_initial_map_fails(self):
        with patch.dict(GLOBALS, PACKAGER=self.packager), \
                patch('subprocess.check_output', return_value=''):
            for value in ([], {'unknown': '1.0.0'}, {'k2-network': 12},
                          {'k2-network': 'v1.0.0'}, {'k2-network': '1.0.0-alpha.1'}):
                with self.subTest(value=json.dumps(value)), self.assertRaises(ValueError):
                    MATRIX(value)

    def test_paths_cover_removed_service_and_shared_package_files(self):
        self.packager['input_paths'] = lambda service, files: {
            Path('services') / service / 'main.go', Path('internal/command/run.go')}
        with patch.dict(GLOBALS, PACKAGER=self.packager), \
                patch('subprocess.check_output', return_value='v1.2.0-k2-network\nv1.0.3-k2-system\n'):
            records = MATRIX({})['include']
        paths = set(records[0]['paths'].split())
        self.assertIn('internal/command', paths)
        self.assertIn('openrc/k2-network', paths)
        self.assertIn('services/k2-network', paths)

    def test_verified_stable_history_without_independent_service_tags(self):
        stable = {'version': '2.0.1', 'source_commit': 'a' * 40, 'input_sha256': 'b' * 64}
        self.packager.update(fingerprint=lambda *args: 'c' * 64, run=lambda *args: 'compiler')
        for candidate, expected in [('2.0.0-beta.1', stable), ('2.0.1-beta.2', stable),
                                    ('2.0.2-alpha.1', None), (None, stable)]:
            history = [stable]
            if candidate:
                history.append({'version': candidate, 'source_commit': 'd' * 40})
            with self.subTest(candidate=candidate), patch.dict(GLOBALS, PACKAGER=self.packager), \
                    patch('subprocess.check_output', return_value='v1.0.0-k2-network\n'):
                record = MATRIX({}, baseline={'k2-system': stable}, history={'k2-system': history})['include'][1]
                anchor = expected or history[-1]
                self.assertEqual(record['bootstrap_version'], anchor['version'].split('-')[0])
                self.assertEqual(record['bootstrap_source'], anchor['source_commit'])
                self.assertEqual(record['initial_version'], '')
                self.assertEqual(record['reuse_version'], '')
