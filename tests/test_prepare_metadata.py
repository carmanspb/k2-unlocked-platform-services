"""Execute the producer metadata command for new and reused service versions."""

import json
import os
from pathlib import Path
import subprocess
import tarfile
import tempfile
import unittest


class PrepareMetadataTests(unittest.TestCase):
    def command(self, required):
        workflow = (Path(__file__).resolve().parents[1] / '.github/workflows/prepare-release.yml').read_text()
        step = workflow.split('      - name: Collect dependencies centrally and assign service versions\n', 1)[1]
        script = step.split('        run: |\n', 1)[1].split('\n      - ', 1)[0]
        script = '\n'.join(line[10:] for line in script.splitlines())
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            python = root / 'python3'
            python.write_text('#!' + os.sys.executable + '\nimport json, os, sys\n'
                              'with open(os.environ["ARGUMENT_LOG"], "a") as out:\n'
                              '    out.write(json.dumps(sys.argv[1:]) + "\\n")\n')
            python.chmod(0o755)
            log = root / 'arguments.jsonl'
            subprocess.run(['bash', '-euc', script], check=True, cwd=root, env={
                **os.environ, 'PATH': str(root) + ':' + os.environ['PATH'], 'ARGUMENT_LOG': str(log),
                'RELEASE_REQUIRED': str(required).lower(), 'RELEASE_TAG': 'v0.1.0-alpha.4',
                'SOURCE_SHA': 'a' * 40, 'GITHUB_REPOSITORY': 'owner/services',
            })
            return [json.loads(line) for line in log.read_text().splitlines()]

    def test_reused_version_reads_existing_metadata_without_publishing(self):
        commands = self.command(False)
        self.assertIn('--allow-existing-version', commands[0])
        self.assertEqual(commands[0][0], '.release-tools/scripts/collect_release_requirements.py')
        self.assertEqual(commands[0][commands[0].index('--release-tag') + 1], 'v0.1.0-alpha.4')
        self.assertNotIn('--allow-existing-version', commands[1])

    def test_new_version_retains_published_collision_guard(self):
        self.assertNotIn('--allow-existing-version', self.command(True)[0])

    def test_release_build_uses_verified_baseline_without_ci_cache(self):
        workflow = (Path(__file__).resolve().parents[1] / '.github/workflows/prepare-release.yml').read_text()
        step = workflow.split('      - name: Build or reuse individual service payloads\n', 1)[1]
        script = step.split('        run: |\n', 1)[1].split('\n      - ', 1)[0]
        for tag in ('v1.2.3', 'v1.2.3-beta.1', 'v1.2.3-alpha.1'):
            for force in ('true', 'false'):
                with self.subTest(tag=tag, force=force):
                    probe = 'python3() { printf "%s\\n" "$@"; }\nsha256sum() { :; }\n'
                    args = subprocess.check_output(['bash', '-euc', probe + script], text=True, env={
                        **os.environ, 'FORCE_REBUILD': force, 'RELEASE_TAG': tag,
                        'GITHUB_REPOSITORY': 'owner/services',
                    }).splitlines()
                    self.assertNotIn('--cache', args)
                    self.assertEqual(args[args.index('--baseline') + 1], '.service-baseline')
                    self.assertEqual('--force-rebuild' in args, force == 'true')

    def test_release_rejects_stale_storage_layout(self):
        repo = Path(__file__).resolve().parents[1]
        workflow = (repo / '.github/workflows/prepare-release.yml').read_text()
        step = workflow.split('      - name: Verify packaged storage layout\n', 1)[1]
        script = step.split('        run: |\n', 1)[1].split('\n      - ', 1)[0]
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            source = Path('services/k2-data-layout/layout-assembled.json')
            (root / source).parent.mkdir(parents=True)
            (root / source).write_bytes((repo / source).read_bytes())
            layout = json.loads((root / source).read_text())
            for stale in (False, True):
                with self.subTest(stale=stale):
                    if stale:
                        layout['shared_directory_permissions'] = [
                            entry for entry in layout['shared_directory_permissions']
                            if entry['path'] != 'printer_data/gcodes'
                        ]
                        (root / 'layout.json').write_text(json.dumps(layout, indent=2) + '\n')
                    with tarfile.open(root / 'k2-platform-services-linux-armv7.tar.gz', 'w:gz') as archive:
                        archive.add(root / ('layout.json' if stale else source),
                                    arcname='./etc/k2-unlocked/data-layout-assembled.json')
                    result = subprocess.run(['bash', '-euc', script], cwd=root, capture_output=True)
                    self.assertEqual(result.returncode, int(stale), result.stderr)
