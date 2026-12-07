# Platform Services release preparation flow

Allow GitHub Actions to create pull requests in the repository workflow
settings. The preparation workflow uses the built-in `GITHUB_TOKEN`.
Approve workflow execution on the generated PR when GitHub prompts for it.

1. Open [Prepare release metadata](https://github.com/carmanspb/k2-unlocked-platform-services/actions/workflows/prepare-release-metadata.yml)
   and select `main`.
2. Enter the target release version, such as `v0.1.0`. Leave the starting tag
   blank to use the latest published stable release, or enter an earlier
   published tag explicitly.
3. Run the workflow. Review the generated PR's `release-metadata.json`,
   including the dependencies and proposed versions for all services.
   Edit the file on the PR branch if needed, then merge the PR.
4. Open [Release Platform Services](https://github.com/carmanspb/k2-unlocked-platform-services/actions/workflows/release.yml)
   on `main` and enter the reviewed version. Optionally enter release highlights.
5. Run the workflow. It validates the reviewed metadata against the build inputs,
   builds the changed services, verifies the archive, creates the tag, and
   publishes the release.

If source changes land after preparation, regenerate the metadata before
publishing. Service versions stay unchanged when their inputs match the
reviewed starting release. A release without prior metadata rebuilds all
services and reconstructs dependencies from merged PR history.

For automated preparation, pass `--service-versions SERVICE_VERSIONS.json` to
`package-services.py --prepare`. The JSON object maps service names to their
independently calculated versions without a `v` prefix. Include a version for
each changed service. Unchanged services retain their original versions and
may be omitted from the map. The metadata records this map in
`service_versions`, and the package step validates it against the service
fingerprints. The aggregate release tag identifies where each newly built
archive is stored. It can differ from the service version.

Existing metadata without `service_versions` continues to use the aggregate
release version for changed services.

Regular CI packages `k2-dev-wifi` for Developer Boot. Release metadata and
release archives omit this development-only service.

CI restores the Go compiler cache and a checksum-verified service payload
cache. Each payload fingerprint includes its Go dependency sources, toolchain,
OpenRC files, packaged assets, and packaging script. Matching payloads retain
their original build source commit. Changed inputs rebuild only the affected
payloads. To rebuild every payload, run **Platform services** manually and
select **force-rebuild**. For local builds, pass `--cache CACHE_DIRECTORY` to
`package-services.py` to reuse payloads, or omit it to rebuild them.
Documentation-only changes keep the required CI job successful while skipping
service tests, Docker validation, and packaging. Explicit release builds run
those checks even when the commit changes only release metadata.

The release includes:

- `release-metadata.json` as reviewed and merged.
- `services-manifest.json`, with the version, source commit, release tag,
  asset name, and SHA-256 of every service.
- Individual archives for all services, including verified copies of unchanged
  service archives with their original versions and checksums, such as
  `k2-network-v0.1.0-linux-armv7.tar.gz`. Each archive contains flat payload
  files such as `k2-network`, `k2-network.init`, and `interfaces`. Package Feed
  maps those names to installation paths.
- `k2-platform-services-linux-armv7.tar.gz` and its SHA-256 file for existing
  firmware assembly consumers.

Verify the [published assets](https://github.com/carmanspb/k2-unlocked-platform-services/releases).
Download the combined archive and checksum to the same directory and run
`sha256sum -c k2-platform-services-linux-armv7.tar.gz.sha256` before use.

The k2-unlocked-ngnix-config payload contains only the shared nginx site and proxy
snippets. It is versioned alongside the other service payloads without a Go
binary. The Package Feed installs it as an architecture-independent APK and
restarts the existing nginx service when it is running.
