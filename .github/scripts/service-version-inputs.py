"""Collect independently versioned service inputs for release calculation."""

import argparse
import json
from pathlib import Path
import re
import runpy
import subprocess

PACKAGER = runpy.run_path(str(Path(__file__).with_name("package-services.py")))
VERSION = r"(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)"


def validate_versions(versions, services):
    if not isinstance(versions, dict) or set(versions) - services:
        raise ValueError("Initial versions must map release service names to stable versions")
    if any(not isinstance(value, str) or not re.fullmatch(VERSION, value) for value in versions.values()):
        raise ValueError("Invalid initial version")


def release_order(entry):
    version, _, suffix = entry['version'].partition('-')
    channel, _, sequence = suffix.partition('.')
    # Stable wins over prereleases of the same numeric version.
    return (*map(int, version.split('.')), not suffix, channel, int(sequence or 0))


def matrix(initial, defaults=None, baseline=None, history=None):
    services = set(PACKAGER["SERVICES"]) - {"k2-dev-wifi"}
    defaults = {} if defaults is None else defaults
    validate_versions(initial, services)
    validate_versions(defaults, services)
    baseline, history = baseline or {}, history or {}
    tags = subprocess.check_output(["git", "tag", "--merged", "HEAD"], text=True).splitlines()
    records = []
    for service in sorted(services):
        stable_baseline = any(re.fullmatch(rf"v{VERSION}-{service}", tag) for tag in tags)
        prior = baseline.get(service, {})
        supplied = initial.get(service, "")
        entries = history.get(service, [])
        # Aggregate releases can publish stable service versions without
        # creating individual Git tags. Use their verified source commits.
        latest = max(entries, key=release_order, default=None)
        if latest:
            bootstrap_version = latest['version'].split('-')[0]
            bootstrap_source = latest['source_commit']
        else:
            bootstrap_version = bootstrap_source = ''
        if (stable_baseline or bootstrap_version) and supplied:
            raise ValueError(f"Service already has a stable or prerelease baseline: {service}")
        if not stable_baseline and not bootstrap_version and not supplied:
            supplied = defaults.get(service, "") or prior.get('version', '').split('-')[0]
        if service == 'k2-timelapse' and not (stable_baseline or bootstrap_version or supplied):
            supplied = '1.0.0'
        if not stable_baseline and not bootstrap_version and not supplied:
            raise ValueError(f"Supply the initial version for {service}")
        paths = PACKAGER["input_paths"](service, PACKAGER["service_files"](service))
        paths = {path.resolve().relative_to(Path.cwd()) for path in paths}
        paths = {path.parent if path.suffix.lower() in {'.go', '.s'} else path for path in paths}
        paths.update({Path('services') / service, Path('openrc') / service})
        paths = sorted(str(path) for path in paths)
        paths.extend([':(exclude)**/*_test.go', ':(exclude)**/*.md'])
        same = bool(prior and prior['input_sha256'] == PACKAGER['fingerprint'](
            service, PACKAGER['service_files'](service), PACKAGER['run']('go', 'version')))
        records.append({"service": service, "paths": " ".join(paths), "initial_version": supplied,
                        "bootstrap_version": bootstrap_version, "bootstrap_source": bootstrap_source,
                        "reuse_version": prior['version'] if same else '',
                        "history_names": [f"v{entry['version']}-{service}" for entry in history.get(service, [])]})
    return {"include": records}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--initial-versions", default="{}")
    parser.add_argument("--default-initial-versions", default="{}")
    parser.add_argument("--baseline", type=Path)
    args = parser.parse_args()
    baseline = json.loads((args.baseline / 'services-manifest.json').read_text())['services'] if args.baseline else {}
    history = json.loads((args.baseline / 'history.json').read_text()) if args.baseline else {}
    print(json.dumps(matrix(json.loads(args.initial_versions), json.loads(args.default_initial_versions), baseline, history)))
