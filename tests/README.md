# Platform services tests

Run the service tests from the repository root with Go 1.25 or newer.

```sh
go vet ./...
go test -race -coverpkg=./... -coverprofile=coverage.out ./...
go tool cover -func=coverage.out
```

Use `go test ./services/k2-system` to run only the system API tests. The
suite uses synthetic factory records, a local Unix socket, and temporary
directories. It does not access a printer or format actual drives.

GitHub Actions cross-compiles the seven binaries with `CGO_ENABLED=0`,
`GOOS=linux`, `GOARCH=arm`, and `GOARM=7`. Download the
`k2-platform-services-linux-armv7` artifact from the workflow run. Verify
its archive with `sha256sum -c k2-platform-services-linux-armv7.tar.gz.sha256`
before importing the tree into a firmware image.

A printer boot is needed to verify display handoff, radio qualification,
factory reads on each board, and the OpenRC dependency chain. Test USB
formatting with a disposable drive.

## Prepare and publish a release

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

Regular CI packages `k2-dev-wifi` for Developer Boot. Release metadata and
release archives omit this development-only service.

The release includes:

- `release-metadata.json` as reviewed and merged.
- `services-manifest.json`, with the version, source commit, release tag,
  asset name, and SHA-256 of every service.
- Individual archives for changed services, such as
  `k2-network-v0.1.0-linux-armv7.tar.gz`. Each archive contains flat payload
  files such as `k2-network`, `k2-network.init`, and `interfaces`. Package Feed
  maps those names to installation paths.
- `k2-platform-services-linux-armv7.tar.gz` and its SHA-256 file for existing
  firmware assembly consumers.

Verify the [published assets](https://github.com/carmanspb/k2-unlocked-platform-services/releases).
Download the combined archive and checksum to the same directory and run
`sha256sum -c k2-platform-services-linux-armv7.tar.gz.sha256` before use.
