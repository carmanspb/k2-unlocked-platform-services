"""Build and version Linux ARMv7 service payloads."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tarfile
import tempfile

SERVICES = {
    "k2-application-settings": {},
    "k2-boot-cleanup": {},
    "k2-bootsplash": {
        "services/k2-bootsplash/boot-splash.gif": "usr/share/k2-unlocked/boot-splash.gif",
    },
    "k2-data-layout": {
        "services/k2-data-layout/layout.json": "etc/k2-unlocked/data-layout.json",
        "services/k2-data-layout/layout-assembled.json": "etc/k2-unlocked/data-layout-assembled.json",
    },
    "k2-dev-wifi": {},
    "k2-network": {
        "services/k2-network/interfaces": "etc/k2-unlocked/network/interfaces",
        "openrc/k2-ssh-prepare/init": "etc/init.d/k2-ssh-prepare",
    },
    "k2-hardware-bus": {
        "services/k2-hardware-bus/recovery-v1.conf": "etc/k2-unlocked/hardware-bus/recovery-v1.conf",
        "services/k2-hardware-bus/readiness-v1.conf": "etc/k2-unlocked/hardware-bus/readiness-v1.conf",
    },
    "k2-timelapse": {
        "services/k2-timelapse/config.cfg": "etc/k2-unlocked/defaults/timelapse/timelapse.cfg",
    },
    "k2-print-watch": {
        "services/k2-print-watch/config.cfg": "etc/k2-unlocked/defaults/print-watch/print-watch.cfg",
        "services/k2-print-watch/runner/licenses/ncnn-LICENSE.txt":
            "usr/share/licenses/k2-print-watch/ncnn-LICENSE.txt",
    },
    "k2-system": {},
    "k2-unlocked-ngnix-config": {
        "services/k2-unlocked-ngnix-config/k2-unlocked.conf": "etc/nginx/http.d/k2-unlocked.conf",
        "services/k2-unlocked-ngnix-config/snippets/k2-creality-print.conf": "etc/nginx/snippets/k2-creality-print.conf",
        "services/k2-unlocked-ngnix-config/snippets/k2-proxy.conf": "etc/nginx/snippets/k2-proxy.conf",
        "services/k2-unlocked-ngnix-config/snippets/k2-web.conf": "etc/nginx/snippets/k2-web.conf",
    },
}
CONFIG_ONLY = {"k2-unlocked-ngnix-config", "k2-hardware-bus"}
TARGET = dict(os.environ, CGO_ENABLED="0", GOOS="linux", GOARCH="arm", GOARM="7")


def run(*args):
    return subprocess.check_output(args, env=TARGET, text=True).strip()


def checksum(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def input_paths(service, files):
    paths = {Path(__file__).resolve(), *(Path(p) for p in files)}
    if service in CONFIG_ONLY:
        return paths
    paths.add(Path("go.mod"))
    if Path("go.sum").is_file():
        paths.add(Path("go.sum"))
    deps = run(
        "go", "list", "-deps", "-f",
        '{{if .Module}}{{if .Module.Main}}{{$dir := .Dir}}{{range .GoFiles}}{{$dir}}/{{.}}{{"\\n"}}{{end}}{{range .SFiles}}{{$dir}}/{{.}}{{"\\n"}}{{end}}{{range .EmbedFiles}}{{$dir}}/{{.}}{{"\\n"}}{{end}}{{end}}{{end}}',
        f"./services/{service}",
    )
    paths.update(Path(line) for line in deps.splitlines() if line)
    if service == "k2-print-watch":
        paths.update(Path("services/k2-print-watch/runner") / name for name in (
            "ncnn_runner.cpp", "build-armv7.sh", "build-release.sh"))
    return paths


def fingerprint(service, files, toolchain):
    paths = input_paths(service, files)
    inputs = {str(path.resolve().relative_to(Path.cwd())): checksum(path) for path in paths}
    if service in CONFIG_ONLY:
        return hashlib.sha256(json.dumps(inputs, sort_keys=True).encode()).hexdigest()
    return hashlib.sha256(json.dumps([toolchain, inputs], sort_keys=True).encode()).hexdigest()


def download(repo, tag, asset, destination):
    run("gh", "release", "download", tag, "--repo", repo, "--pattern", asset, "--dir", str(destination))


def previous_manifest(repo, base_tag, temp):
    if not base_tag:
        return {}
    release = json.loads(run("gh", "release", "view", base_tag, "--repo", repo,
                             "--json", "isDraft,assets"))
    if release["isDraft"]:
        raise ValueError(f"{base_tag} is a draft")
    if not any(asset["name"] == "services-manifest.json" for asset in release["assets"]):
        return {}
    download(repo, base_tag, "services-manifest.json", temp)
    previous = json.loads((temp / "services-manifest.json").read_text())
    if previous["schema_version"] != 1 or previous["release_tag"] != base_tag:
        raise ValueError(f"Invalid service manifest for {base_tag}")
    return previous["services"]


def service_files(service):
    if service == "k2-unlocked-ngnix-config":
        return SERVICES[service].copy()
    files = {f"openrc/{service}/init": f"etc/init.d/{service}", **SERVICES[service]}
    conf = f"openrc/{service}/conf"
    if Path(conf).is_file():
        files[conf] = f"etc/conf.d/{service}"
    return files


def service_plan(tag, previous, versions=None):
    if versions is not None:
        if not isinstance(versions, dict) or set(versions) - SERVICES.keys():
            raise ValueError("Service versions must map known services to versions")
        for version in versions.values():
            if not isinstance(version, str) or not re.fullmatch(
                r"(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)"
                r"(?:-(?:alpha|beta|rc)\.[1-9][0-9]*)?", version
            ):
                raise ValueError("Invalid service version")
    toolchain = run("go", "version")
    proposed = {}
    for service in SERVICES:
        if tag and service == "k2-dev-wifi":
            continue
        digest = fingerprint(service, service_files(service), toolchain)
        prior = previous.get(service, {})
        if prior.get("input_sha256") == digest:
            if versions is not None and versions.get(service, prior["version"]) != prior["version"]:
                raise ValueError(f"Unchanged service version must be preserved: {service}")
            proposed[service] = prior
        else:
            version = tag.removeprefix("v") if versions is None else versions.get(service)
            if versions is not None and (not version or version == prior.get("version")):
                raise ValueError(f"Changed service needs a new version: {service}")
            proposed[service] = {
                "version": version,
                "release_tag": tag,
                "asset": f"{service}-{tag}-linux-armv7.tar.gz",
                "input_sha256": digest,
            }
    return proposed


def reviewed_metadata(path, tag, repo, previous, *, validate_source=True, service_versions=None):
    metadata = json.loads(path.read_text())
    if (metadata["schema_version"] != 1 or metadata["release_tag"] != tag
            or metadata["repository"] != repo):
        raise ValueError("Release metadata does not match the requested release")
    if validate_source:
        subprocess.run(["git", "merge-base", "--is-ancestor", metadata["commit"], "HEAD"], check=True)
        subprocess.run(["git", "diff", "--exit-code", metadata["commit"], "HEAD",
                        "--", ".", ":(exclude)release-metadata.json"], check=True)
    if service_versions is not None:
        metadata["service_versions"] = service_versions
    proposed = service_plan(tag, previous, metadata.get("service_versions"))
    if validate_source and metadata["services"] != proposed:
        raise ValueError("Service versions or build inputs changed since preparation")
    return metadata, proposed


def payload_name(target):
    path = Path(target)
    if path.parent == Path("etc/init.d"):
        return f"{path.name}.init"
    if path.parent == Path("etc/conf.d"):
        return f"{path.name}.conf"
    return path.name


def add_to_combined(service, files, payload, combined):
    """Retain the rootfs layout of the combined firmware input."""
    targets = {} if service in CONFIG_ONLY else {service: f"usr/sbin/{service}"}
    if service == "k2-print-watch":
        targets["runner"] = "usr/lib/k2-unlocked/print-watch/runner"
    targets.update({payload_name(target): target for target in files.values()})
    with tarfile.open(payload) as stream:
        members = {str(Path(member.name)): member for member in stream.getmembers()
                   if member.isfile()}
        if set(members) != set(targets):
            raise ValueError(f"Unexpected files in {service} payload")
        for name, target in targets.items():
            path = combined / target
            path.parent.mkdir(parents=True, exist_ok=True)
            with stream.extractfile(members[name]) as source, path.open("xb") as output:
                shutil.copyfileobj(source, output)
            path.chmod(members[name].mode & 0o777)


def build(service, files, root):
    root.mkdir(parents=True)
    if service not in CONFIG_ONLY:
        binary = root / service
        run("go", "build", "-buildvcs=false", "-trimpath", "-ldflags=-s -w",
            "-o", str(binary), f"./services/{service}")
        if (
            "ARM" not in next(line for line in run("readelf", "-h", str(binary)).splitlines() if "Machine:" in line)
            or not any(line.strip().endswith(("GOARM=7", "GOARM=7,hardfloat"))
                       for line in run("go", "version", "-m", str(binary)).splitlines())
            or "INTERP" in run("readelf", "-l", str(binary))
        ):
            raise ValueError(f"{service} is not a static ARMv7 binary")
        if service == "k2-print-watch":
            runner = root / "runner"
            override = os.environ.get("K2_PRINT_WATCH_RUNNER")
            if override:
                shutil.copyfile(override, runner)
            else:
                subprocess.run(["sh", "services/k2-print-watch/runner/build-release.sh",
                                str(runner)], check=True)
            if ("ARM" not in next(line for line in run("readelf", "-h", str(runner)).splitlines()
                                  if "Machine:" in line)
                    or "INTERP" in run("readelf", "-l", str(runner))):
                raise ValueError("print-watch runner is not a static ARMv7 binary")
            runner.chmod(0o755)
    for source, target in files.items():
        path = root / payload_name(target)
        shutil.copyfile(source, path)
        path.chmod(0o755 if target.startswith("etc/init.d/") else 0o644)


def archive(root, path):
    run("tar", "--sort=name", "--mtime=@0", "--owner=0", "--group=0",
        "--numeric-owner", "-C", str(root), "-czf", str(path), ".")


def build_payload(service, files, entry, payload, work, cache):
    cached = cache / service / entry["input_sha256"] if cache else None
    if cached and (cached / "manifest.json").is_file() and (cached / "payload.tar.gz").is_file():
        record = json.loads((cached / "manifest.json").read_text())
        if (record.get("input_sha256") != entry["input_sha256"]
                or record.get("sha256") != checksum(cached / "payload.tar.gz")):
            raise ValueError(f"Cached payload checksum mismatch for {service}")
        shutil.copyfile(cached / "payload.tar.gz", payload)
        print(f"Reusing cached {service}", flush=True)
        return record
    print(f"Building {service}", flush=True)
    root = work / service
    build(service, files, root)
    archive(root, payload)
    record = {"input_sha256": entry["input_sha256"], "sha256": checksum(payload),
              "source_commit": run("git", "rev-parse", "HEAD")}
    if cached:
        cached.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(payload, cached / "payload.tar.gz")
        (cached / "manifest.json").write_text(json.dumps(record, sort_keys=True) + "\n")
    return record


def selected_previous(repo, metadata, temp, baseline=None):
    if baseline is None:
        return previous_manifest(repo, metadata["starting_tag"], temp)
    manifest = json.loads((baseline / "services-manifest.json").read_text())
    if manifest["schema_version"] != 1 or set(manifest["services"]) - SERVICES.keys():
        raise ValueError("Invalid local service baseline")
    for entry in manifest["services"].values():
        if Path(entry["asset"]).name != entry["asset"] or not re.fullmatch(r'[0-9a-f]{64}', entry["sha256"]):
            raise ValueError("Unsafe local service baseline asset")
    return manifest["services"]


def reuse_payload(service, files, entry, repo, temp, output, baseline, force):
    payload = temp / entry["asset"]
    if force:
        build_payload(service, files, entry, payload, temp, None)
    elif baseline is None:
        download(repo, entry["release_tag"], entry["asset"], temp)
    else:
        shutil.copyfile(baseline / entry["asset"], payload)
    if checksum(payload) != entry["sha256"]:
        raise ValueError(f"Unchanged payload checksum differs for {service}")
    shutil.copyfile(payload, output / payload.name)
    return payload


def package(output, tag, repo, metadata_path=None, cache=None, baseline=None, force_rebuild=False):
    output = output.resolve()
    output.mkdir(parents=True, exist_ok=True)
    manifest = {}
    with tempfile.TemporaryDirectory() as work:
        temp = Path(work)
        if tag:
            metadata = json.loads(metadata_path.read_text())
            previous = selected_previous(repo, metadata, temp, baseline)
            _, proposed = reviewed_metadata(metadata_path, tag, repo, previous)
        else:
            previous = {}
            proposed = service_plan(tag, previous)
        combined = temp / "combined"
        combined.mkdir()
        for service in proposed:
            files = service_files(service)
            entry = proposed[service].copy()
            prior = previous.get(service, {})
            if prior and entry == prior:
                payload = reuse_payload(service, files, entry, repo, temp, output, baseline, force_rebuild)
                print(f"Reusing {service} from {entry['release_tag']}", flush=True)
            else:
                payload = (output if tag else temp) / entry["asset"]
                entry.update(build_payload(service, files, entry, payload, temp, None if force_rebuild else cache))
            manifest[service] = entry
            add_to_combined(service, files, payload, combined)
        payload = output / "k2-platform-services-linux-armv7.tar.gz"
        archive(combined, payload)
        payload.with_suffix(".gz.sha256").write_text(f"{checksum(payload)}  {payload.name}\n")
    if tag:
        (output / "services-manifest.json").write_text(json.dumps({
            "schema_version": 1,
            "release_tag": tag,
            "source_commit": run("git", "rev-parse", "HEAD"),
            "services": manifest,
        }, indent=2, sort_keys=True) + "\n")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path)
    parser.add_argument("--tag", default="")
    parser.add_argument("--repo", default="")
    parser.add_argument("--metadata", type=Path)
    parser.add_argument("--prepare", action="store_true")
    parser.add_argument("--service-versions", type=Path,
                        help="JSON map of independent service versions used during preparation")
    parser.add_argument("--cache", type=Path, help="Directory for checksum-verified service payload reuse")
    parser.add_argument("--baseline", type=Path, help="Verified local service baseline and payloads")
    parser.add_argument("--force-rebuild", action="store_true", help="Rebuild and verify unchanged payloads too")
    args = parser.parse_args()
    if args.prepare:
        metadata = json.loads(args.metadata.read_text())
        versions = json.loads(args.service_versions.read_text()) if args.service_versions else None
        with tempfile.TemporaryDirectory() as work:
            previous = selected_previous(args.repo, metadata, Path(work), args.baseline)
            metadata, proposed = reviewed_metadata(args.metadata, args.tag, args.repo,
                                                   previous, validate_source=False,
                                                   service_versions=versions)
        metadata["services"] = proposed
        args.metadata.write_text(json.dumps(metadata, indent=2, sort_keys=True) + "\n")
    else:
        package(args.output, args.tag, args.repo, args.metadata, args.cache, args.baseline, args.force_rebuild)
