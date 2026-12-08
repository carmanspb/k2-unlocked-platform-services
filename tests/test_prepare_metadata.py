"""Execute the producer metadata command for new and reused service versions."""

import json
import os
from pathlib import Path
import subprocess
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
