# Platform Services release preparation flow

## Prepare candidate assets

Use **Prepare Platform Services release assets** to build the complete service
collection before distribution approval. Select `develop` for alpha or beta,
or `main` for stable. Stable preparation verifies the merged develop-to-main
promotion and builds its identical develop source. During migration, store the
owner-selected aggregate version in `K2_INITIAL_VERSION` and the per-service
JSON version map in `K2_INITIAL_SERVICE_VERSIONS` repository variables.
These persistent defaults apply only until their respective stable baselines
exist. You can also supply `initial-version` and `initial-versions` explicitly
for migration. Later runs calculate aggregate and service versions automatically.

The workflow collects dependencies centrally, generates the shared categorized
notes, verifies service behavior, and builds or reuses payloads. Download its
`service-release-assets` artifact to inspect the complete service manifest,
individual archives, aggregate archive, release metadata, notes, and source
provenance. The workflow summary records the artifact ID and SHA-256 digest.
The `candidate-build.json` record includes `release_required`. When verified
same-channel service fingerprints match, this flag is false and all aggregate
and individual versions remain unchanged. Dependency metadata still reaches
Package Feed so runtime requirement changes can produce an APK revision.
Pass that exact artifact identity to central Package Feed preparation. The
workflow creates no metadata PR or GitHub Release.

The central coordinator reviews the dependency combination before generating
APKs. It creates release drafts for alpha/beta or publishes stable releases
after the applicable distribution promotion. Finalization reserves namespaced
service tags only for changed services and preserves original source identity
for reused payloads.

## Release through the root coordinator

Before enabling releases, deploy the root coordinator and finalization control
workflows and the prepared component publisher. The owner reviews that setup
before retiring legacy entry points. Configure initial versions once using the
repository variables described in this guide.

1. Start the root release coordinator in `k2-unlocked` and select Platform
   Services and the release channel.
2. Review and approve the complete dependency map in Package Feed. The workflow
   verifies service payloads and produces only affected APKs after that approval.
3. Review and merge the distribution integration and promotion PRs. Finalization
   publishes the exact validated service payloads and selected aggregate and
   namespaced stable tags after the applicable firmware checks.

The old metadata-PR preparation and standalone service publishing workflows are
retired. Tag and release events do not build or publish service payloads. CI and
manual force rebuilds remain available for diagnostics and produce artifacts
without publishing a release. Do not create a release or tag to trigger builds.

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

## Calculate independent versions

Run **Calculate service versions** from the source branch, or call
`service-versions.yml` from release preparation. The workflow reads each
service's shipped inputs, including the Go packages it imports, and calls the
shared semantic version calculator with that service's namespace.

During migration, supply **initial-versions** as a JSON object containing the
owner-selected versions, for example `{"k2-network":"1.2.0"}`. Every service
without an existing stable namespaced tag needs an initial version. The
workflow creates no tags. After a stable release, its namespaced tags
(`v1.2.0-k2-network`, for example) provide the next calculation's baseline.

Download the `service-versions` workflow artifact. Pass its
`service-versions.json` to `package-services.py --prepare --service-versions`.
The accompanying `service-version-plan.json` records each service, calculated
version, proposed stable tag, and source commit for central release review.
The producer reads independently numbered alpha and beta versions from service
entries in verified aggregate release manifests, including drafts. It preserves
unchanged service versions and advances only affected service counters. Draft
inspection and payload retrieval run in an isolated job with `contents: write`;
version calculation and packaging consume its verified local artifact with read
permissions. No per-service draft releases are created.

Regular CI packages `k2-dev-wifi` for Developer Boot. Release metadata and
release archives omit this development-only service.

The compiler patch version is pinned in `go.mod`, which each compiled service
includes in its version paths and payload fingerprint. Updating that pin therefore
bumps affected service versions before rebuilding their payloads.

CI restores the Go compiler cache and a checksum-verified service payload
cache. Each payload fingerprint includes its Go dependency sources, toolchain,
OpenRC files, packaged assets, and packaging script. Matching payloads retain
their original build source commit. Changed inputs rebuild only the affected
payloads. To rebuild every payload, run **Platform services** manually and
select **force-rebuild**. Candidate preparation also rebuilds unchanged payloads
when this option is selected and requires their bytes to match the original
checksums. For local builds, pass `--cache CACHE_DIRECTORY` to
`package-services.py` to reuse payloads, or omit it to rebuild them.
Documentation-only changes keep the required CI job successful while skipping
service tests, Docker validation, and packaging. Explicit candidate preparation runs those checks even when service inputs are
unchanged, then reuses verified payloads when possible.

The release includes:

- `release-metadata.json` collected from the selected source and approved with
  the complete package dependency map.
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
