"""Collect verified service baselines and counters without creating releases."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import runpy
import shutil
import subprocess
import sys
import tempfile

SHA = re.compile(r'[0-9a-f]{40}')
HASH = re.compile(r'[0-9a-f]{64}')
VERSION = re.compile(r'v(\d+)\.(\d+)\.(\d+)(?:-(alpha|beta)\.([1-9][0-9]*))?')


def api(repository, endpoint):
    return json.loads(subprocess.check_output(['gh', 'api', f'repos/{repository}/{endpoint}'], text=True))


def releases(repository):
    data = subprocess.check_output(['gh', 'api', '--paginate', f'repos/{repository}/releases?per_page=100',
                                    '--jq', '.[] | @json'], text=True)
    return [json.loads(line) for line in data.splitlines() if line]


def checksum(path):
    with path.open('rb') as stream:
        return hashlib.file_digest(stream, 'sha256').hexdigest()


def download(repository, release, name, folder):
    asset = next((item for item in release['assets'] if item['name'] == name), None)
    if not asset or Path(name).name != name:
        raise ValueError(f'Missing or unsafe service baseline asset: {name}')
    path = folder / name
    with path.open('xb') as output:
        subprocess.run(['gh', 'api', '-H', 'Accept: application/octet-stream',
                        f"repos/{repository}/releases/assets/{asset['id']}"], stdout=output, check=True)
    if asset.get('digest') and asset['digest'] != f'sha256:{checksum(path)}':
        raise ValueError(f'Service baseline API checksum differs: {name}')
    return path


def release_key(release, channel):
    match = VERSION.fullmatch(release['tag_name'])
    if not match or (match[4] and match[4] != channel):
        return None
    return (*map(int, match.groups()[:3]), int(match[4] is None), int(match[5] or 0))


def read_manifest(repository, release, source, folder, ancestry):
    if not any(item['name'] == 'services-manifest.json' for item in release['assets']):
        return None
    path = download(repository, release, 'services-manifest.json', folder)
    manifest = json.loads(path.read_text())
    commit = manifest['source_commit']
    if manifest['schema_version'] != 1 or manifest['release_tag'] != release['tag_name'] or not SHA.fullmatch(commit):
        raise ValueError('Service baseline manifest identity differs from its release')
    target = release['target_commitish'] if release['draft'] else api(repository, f"commits/{release['tag_name']}")['sha']
    if target != commit:
        raise ValueError('Service baseline release does not identify its exact source')
    return manifest if ancestry(repository, commit, source) else None


def validate_entries(manifest, services, repository, source, ancestry):
    if set(manifest['services']) - services:
        raise ValueError('Unknown service in channel baseline')
    assets = set()
    for name, entry in manifest['services'].items():
        if (not HASH.fullmatch(entry['sha256']) or not HASH.fullmatch(entry['input_sha256'])
                or not SHA.fullmatch(entry['source_commit']) or not VERSION.fullmatch('v' + entry['version'])
                or Path(entry['asset']).name != entry['asset'] or entry['asset'] in assets
                or not ancestry(repository, entry['source_commit'], source)):
            raise ValueError(f'Invalid service baseline identity: {name}')
        assets.add(entry['asset'])


def collect(repository, source, channel, destination, packager, ancestry):
    services = set(packager['SERVICES']) - {'k2-dev-wifi'}
    history, candidates = {}, []
    destination.mkdir()
    with tempfile.TemporaryDirectory() as work:
        for release in sorted(releases(repository), key=lambda record: record['id']):
            key = release_key(release, channel)
            if not VERSION.fullmatch(release['tag_name']):
                continue
            folder = Path(work) / str(release['id'])
            folder.mkdir()
            manifest = read_manifest(repository, release, source, folder, ancestry)
            if manifest is None:
                continue
            validate_entries(manifest, services, repository, source, ancestry)
            if key is not None:
                candidates.append((key, release, manifest, folder))
            for service, entry in manifest['services'].items():
                history.setdefault(service, []).append(entry)
        previous = {'schema_version': 1, 'release_tag': '', 'source_commit': source, 'services': {}}
        if candidates:
            _, release, previous, folder = max(candidates, key=lambda item: item[0])
            for entry in previous['services'].values():
                payload = download(repository, release, entry['asset'], folder)
                if checksum(payload) != entry['sha256']:
                    raise ValueError('Service baseline payload checksum differs')
                shutil.copyfile(payload, destination / payload.name)
        (destination / 'services-manifest.json').write_text(json.dumps(previous, sort_keys=True) + '\n')
        (destination / 'history.json').write_text(json.dumps(history, sort_keys=True) + '\n')
    return previous


def unchanged(previous, packager):
    services = set(packager['SERVICES']) - {'k2-dev-wifi'}
    if set(previous['services']) != services:
        return False
    toolchain = packager['run']('go', 'version')
    return all(previous['services'][service]['input_sha256'] == packager['fingerprint'](
        service, packager['service_files'](service), toolchain) for service in services)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--repository', required=True)
    parser.add_argument('--source', required=True)
    parser.add_argument('--channel', choices=['alpha', 'beta', 'stable'], required=True)
    parser.add_argument('--tooling', type=Path, required=True)
    parser.add_argument('--output', type=Path, required=True)
    args = parser.parse_args()
    sys.path.insert(0, str(args.tooling / 'scripts'))
    from candidate_sources import release_source_contains
    packager = runpy.run_path(str(Path(__file__).with_name('package-services.py')))
    previous = collect(args.repository, args.source, args.channel, args.output, packager, release_source_contains)
    same = unchanged(previous, packager)
    with open(os.environ['GITHUB_OUTPUT'], 'a') as output:
        output.write(f"release-required={str(not same).lower()}\n")
        output.write(f"tag={previous['release_tag']}\n")
